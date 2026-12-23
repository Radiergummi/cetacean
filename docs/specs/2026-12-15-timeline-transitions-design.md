# Transitions in the timeline — design

A task that fails is recorded as "task updated". So is a node going down, a node being drained, a
service rolling back, a deploy and a scale-up. The cache sees each of these happen — `SetTask`
already counts a failure as a restart — but the entry it writes keeps only the action, so the
dashboard's history, `get_events`, the feeds and the CSV export cannot tell a failure from a
rename. This design records what changed on each entry.

It comes before the MCP Events extension (`io.modelcontextprotocol/events`), which will serve the
timeline as event streams. With transitions recorded, an event such as `task.failed` is a filter
over the timeline (`type:task state:failed`), replayable from a cursor like everything else, rather
than detection code of its own.

Filtering goes through the one filter language of
[#605](https://github.com/Radiergummi/cetacean/issues/605), designed in
`2026-12-22-structured-filters-design.md` and called "the filter design" below. This design adds
fields to that language and no parameter of its own.

## Goals

- Every change entry for a task, node or service carries the transitions it made, in the fixed set
  below, from the state before to the state after.
- A failed task's entry carries Docker's error message.
- The History can be filtered by the state an entry reached, through fields in the filter
  language, so the REST history, `get_events`, the feeds and the CSV export all read the same
  condition the same way.
- The dashboard's history and activity feeds say what happened ("Failed: non-zero exit (1)",
  "Went down", "Drained", "Rolled back", "Scaled from 3 to 5", "Image changed").
- Entries recovered from Docker's event buffer after a gap carry the transitions Docker reports.

## Non-goals

- **A diff of the whole service definition.** Environment, mounts, secrets, labels and the rest
  stay out; they need their own presentation and their own decisions about what is sensitive.
- **Backfilling old entries.** Their states were never recorded. They keep no transitions and read
  as they do today.
- **Transitions on recovered task entries.** Docker keeps no task events, so there is nothing to
  read them from.
- **A filter parameter of its own.** `/history` gets no `state` parameter and `get_events` no
  `states` argument; `query` is the one way to filter.
- **Filtering by the value an entry left, by a replica count or by an image.** A bare word still
  finds those values, as [below](#the-filter).
- **A filter control in the dashboard.** The History page gets no new control. A link can carry
  `query=state:failed` once the dashboard reads `query`, and the filter design's input completes
  the fields from the served field list.
- **The Events extension itself.** Its own design follows this one.

## Anti-goals

- **Hiding failures from an existing filter.** Anything that selects `update` entries today must
  still see a failure, a drain or a rollback.
- **Claiming a transition nobody saw.** A `from` is only ever the value the cache held before the
  change, or the one Docker's event reports. When there was none, it is empty.

## Approaches

**Recording the change next to `update`, or as new actions.** New actions — `fail`, `down`,
`drain`, `rollback` — read naturally and the existing action filter would select them. But
`update` is a value in the REST API, MCP, the feeds and saved dashboard links, and every filter on
it would stop matching failures without any error. Chosen: the action stays `update`, and the
entry gains the transitions.

**A list of transitions, or one field per transition.** Fixed fields (`taskState`, `nodeStatus`,
`replicas`, …) are explicit, but most are empty on any one entry, and every new one is a schema
change in the API, the store, the CSV columns and the frontend type. Chosen: a list of
`{field, from, to}`, where `field` comes from a closed set the API documents.

**A `state` parameter, or fields in the filter language.** The first draft gave `/history` a
repeatable `state` parameter and `get_events` a `states` array. The filter design has since made
`query` the one way to filter and deprecates the History's `tag`, `author`, `kind` and `matchAny`
parameters, so a `state` parameter would ship already deprecated. Chosen: the History's field set
gains fields.

**One `state` field for every transition, or a field per transition.** One field is closest to the
first draft, but its values would mix four vocabularies, with `pause` an availability and `paused`
an update state. The resource lists already call these `state` and `availability`, and a word
should mean on the History what it means on a list. Chosen: a field per transition that is a
state, named as the transition is.

## The model

`cache.HistoryEntry` gains:

```go
// Transitions are what this change moved, in the order of transitionFields;
// empty on an entry recorded before they were kept.
Transitions []Transition `json:"transitions,omitempty"`

// Error is Docker's error on a task that reached a failure state.
Error string `json:"error,omitempty"`
```

```go
type Transition struct {
	Field string `json:"field"`
	From  string `json:"from,omitempty"`
	To    string `json:"to"`

	// At is when Docker says the value was reached, where it says.
	At time.Time `json:"at,omitzero"`
}
```

A transition is recorded only when the value differs. On a create, `From` is empty and the
transition records the state the resource was first seen in. A value that disappears records no
transition: a service switched from replicated to global mode has no `replicas` to move to.

An entry's own time is when Cetacean saw the change. A task's `state` transition also carries
`at`, Docker's `Status.Timestamp`, because the two can be minutes apart: the task poll and a full
sync find a failure after it happened, and several at once. Nodes and services report no such
time, so their transitions have none.

| Type | `field` | Read from | Values |
|---|---|---|---|
| task | `state` | `Status.State` | Docker's task states: `new` … `running`, `complete`, `failed`, `rejected`, `shutdown`, `orphaned`, `remove` |
| node | `state` | `Status.State` | `unknown`, `down`, `ready`, `disconnected` |
| node | `availability` | `Spec.Availability` | `active`, `pause`, `drain` |
| service | `update_state` | `UpdateStatus.State` | `updating`, `paused`, `completed`, `rollback_started`, `rollback_paused`, `rollback_completed` |
| service | `replicas` | `Spec.Mode.Replicated.Replicas` | a count; absent for global and job modes |
| service | `image` | `Spec.TaskTemplate.ContainerSpec.Image` | the image reference as written, digest included |

A `field` value is spelled as the filter language spells its fields, in snake case, so the
transition and the field that filters by it share one name (*our call*; the first draft had
`updateState`).

`Error` is `Status.Err` when a task enters a state `cache.IsFailureState` accepts, and empty
otherwise. It is Docker's text, not the container's output, and is cut at 1,000 characters: a
crash loop repeats it on every failure. It is named as the task lists'
`error` field is; MCP's timeline entry already uses `message` for the action.

Task states are recorded on every hop, as the entries already are; a task's life reads
`new → pending → … → running`. Nothing is suppressed: an agent waiting for `running` needs that
hop as much as one waiting for `failed`.

### Where the values come from

- **Watched changes.** `SetTask` and `SetService` hold the old and new object under the cache lock
  already; nodes go through `ResourceMap.Set`, which has both. The task poll, which catches tasks
  on nodes whose container events never reach this engine, goes through `SetTask` too. Each
  computes the transitions and passes them on the `Event`, and `notify` copies them onto the
  entry with the rest.
- **Recovered changes.** `internal/docker/recover.go` reads Docker's buffered events, whose
  `Actor.Attributes` carry old and new values for swarm nodes and services. The attribute names
  (`state.old`/`state.new`, `availability.old`/`availability.new`, `updatestate.old`/
  `updatestate.new`, `replicas.old`/`replicas.new`, `image.old`/`image.new`) must be checked
  against a real daemon before relying on them; the e2e lane is where that happens.

## The filter

The History's field set, which the filter design puts in `internal/cluster`, gains three keyword
fields: one for each transition that is a state.

| Field | Values | Matches an entry whose |
|---|---|---|
| `state` | Docker's task states and the node states, together | `state` transition reached the value |
| `availability` | `active`, `pause`, `drain` | `availability` transition reached it |
| `update_state` | `updating`, `paused`, `completed`, `rollback_started`, `rollback_paused`, `rollback_completed` | `update_state` transition reached it |

```
type:task state:failed                        task failures
state:failed OR state:rejected                either
type:node state:down OR availability:drain    a node that went down or was drained
update_state:rollback_started                 a rollback beginning
-state:running                                everything but an arrival at running
```

A field reads the value reached, never the one left. `replicas` and `image` are not fields
(*our call*): a count or an image is not a state, and each can become a field later without
changing anything recorded.

**What a field means per kind of entry**, in the filter design's terms:

| Field | Change | Annotation | Gap |
|---|---|---|---|
| `state`, `availability`, `update_state` | the value its transition of that name reached; empty when it made none | empty | unknown |

- **Empty** means no condition on the field matches, so its negation does. A rename, a scale and
  every entry recorded before transitions were kept are left out by `state:failed` and listed by
  `-state:failed`. Old entries are not unknown (*our call*): treating them so would list the whole
  old history under every state.
- **A gap is unknown**, so `state:failed` keeps it. A failure during the gap went unrecorded, and a
  caller waiting for one should see that it may have missed it. The first draft left gaps out.
- **A value outside a field's set is refused** with `FLT002`, as for any keyword field. The first
  draft matched nothing.
- **`ready` is both a task state and a node state.** `type` narrows, and the docs say so.

Everything that reads `query` on the History gets the fields with no code of its own: `/history` as
JSON and CSV, `get_events`, `GET /api/filters`, and the dashboard's completion.

**Feeds.** A feed reads `query` with the History's fields, so a list's feed can follow a state:
`/tasks?query=state:failed` as a feed is the task failures. A list's feed holds one type's changes,
and on it a field that type never carries is refused (*our call*). The fields per type are `state`
for tasks and nodes, `availability` for nodes and `update_state` for services. The case this
catches is the service list, whose own `state` is the derived one the dashboard shows and shares
only its name with the History's: without the refusal `/services?query=state:failed` would link a
feed that accepts the query and is always empty.

**Bare words.** On the History a bare word matches everything a row shows, which now includes a
transition's `from` and `to` values and the error (*our call*). It matches the values, not the
dashboard's wording: `drain` finds a drain, `drained` does not, as `update` finds an update today
and `updated` does not. The deprecated `search` matches the same text. On a feed a bare word
matches the entry's title, which is the dashboard's wording.

## Storage

`transitions` and `error` are stored in the timeline's `detail` document, which
`2026-12-22-storage-consolidation-design.md` introduces together with its rules: no column per
field, `NULL` when an entry has neither, an unreadable detail dropped instead of failing the
restore, and the store's contract suite covering both. This work ships the `detail` column, being
its first user, and needs no other migration. Filters are evaluated in Go on the entries read,
so nothing queries inside the document.

That design also retires `summary`, the entry field nothing ever wrote, which transitions replace.

## Surfaces

- **API.** `HistoryEntry` in `api/openapi.yaml` gains `transitions` and `error`, with the closed
  set of fields documented and the rule that a client ignores a field it does not know. The JSON-LD
  context in `internal/api/context.go` gains the terms. `docs/api.md` describes them and the three
  fields.
- **CSV.** The history export gains `transitions` (rendered `field: from -> to`, joined with `; `)
  and `error` columns at the end, and loses `summary`, which nothing ever filled.
- **Feeds.** An entry's Atom title uses the same wording as the dashboard.
- **SSE.** Unchanged (*our call*). The stream carries resource events, not history entries, and
  the dashboard's history refetches `/history` when it fires. Events will be served from the
  timeline, not from this stream.
- **MCP.** `projection.TimelineEntry` gains both fields. `get_events` gains no argument; its
  `query` reads the three fields.
- **Dashboard.** `describeChange` in `frontend/src/lib/timeline.ts` words an update from its
  transitions when it has them, and any other change from its action: a task that is created
  reads "Created", not "New". The one exception is a task first seen after it had failed, which
  the task poll produces for a crash loop on a worker: it reads as the failure it is. One entry
  with several transitions names the most telling one first: a task or node `state`, then
  `update_state`, then `availability`, then `replicas`, then `image`. The error follows a
  failure. `api/types.ts` gains the fields; the demo data gains a failure, a drain and a
  rollback.
- **Docs and changelog.** `docs/dashboard.md` and `docs/mcp-tools.mdx` where they describe the
  history; a CHANGELOG entry.

## Delivery

Two pull requests, each leaving `main` releasable:

1. **Recording and showing.** The model, the storage, the recovered changes, and every surface
   above. A bare word and `search` match the new values. Nothing here needs the filter design.
2. **The fields.** `state`, `availability` and `update_state` in the History's field set, the rule
   for a list's feed, and their docs and end-to-end cases. It needs the filter design's second
   pull request, which brings `query` to `/history` and the feeds. `get_events` and the dashboard
   read the fields once that design's third and fourth land, with no further change here.

## What changes in the filter design

- Its History row gains `state`, `availability` and `update_state`.
- Its example of a query a feed refuses, `state:running`, stops being one on a task or node feed.
  `exit_code>0` still is.

## Left to the builder

- The exact dashboard wording for each value, within the examples above.
- How a digest-pinned image is shortened for display; the API keeps it whole.
- Whether `Transition` lives in `internal/cache` or a smaller package both `cache` and `docker`
  can import.
