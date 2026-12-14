# Waiting on logs over MCP — design

An agent following a deploy, or waiting for a job to say it finished, has only `get_logs`, a
one-shot read. Following means calling it in a loop, and an agent in Claude Code can't wait between
calls: foreground `sleep` is blocked and `/loop` wakes it no more than once a minute. This design
lets one call block until the log says something worth answering.

## Why not a push stream

MCP 2026-07-28 has no channel for streaming data:

- `notifications/resources/updated` carries only a URI, so the client has to read the resource
  again. Claude Code doesn't show these notifications to the model anyway.
- `notifications/progress` is meant for status, not data, and the model sees only the final tool
  result.
- The tasks extension has no way to return partial results, and `notifications/message` is
  deprecated.

An agent sees what a tool call returns. So the call should return when the answer exists, the way
`watch` already does for a deploy.

## Approaches

- **A. `wait` on `get_logs` (chosen).** Same scopes, filters and cursor. Following is "call again
  with the cursor". The cost is that one tool now behaves two ways, and its description has to
  explain both.
- **B. A separate `follow_logs` tool.** Simpler to describe, but it repeats every argument of
  `get_logs`.
- **C. A subscribable logs resource.** No help to the client this is for, which never sees the
  notification.

## Proposal

**`wait`** is a number of seconds, at most 300 (as for `watch`). If a read with `wait` finds lines
matching the filters, it returns them at once, exactly as it would without `wait`. If none match,
it blocks until a matching line arrives or `wait` runs out.

**`since` defaults to the moment of the call when `wait` is given.** "Wait for the next error"
must not return last hour's error. A caller can still pass an earlier `since` or a cursor. The
default doesn't apply without `wait`, so plain reads are unchanged.

**The follow.** The wait opens Docker's follow stream for live lines only (`tail=0`) before it
runs the one-shot read, so a line written between the two lands in one of them. Live lines aren't
filtered by time: each task's timestamps come from its node's clock, and a node running behind
Cetacean would otherwise have its new output dropped. The wait collects lines that pass `level`
and `contains`. After the first match it keeps collecting for a short grace period, about a
second, so a burst comes back as one batch, then returns. `tail` caps the batch as it does now.

**How it ends.** The result is the existing `LogResourceResponse`, with a cursor that feeds the
next call. A new field, `timedOut`, is set when `wait` ran out with no match. The lines are then
empty and the cursor is the `since` that was used, so the next call picks up where this one
stopped. A task read whose task exits during the wait ends early with a `note` saying so.
The first read's `note` and `truncated` carry over, so a stack wait over more than 25 services
says which ones it never followed.

**Scopes.** `wait` is accepted for `service`, `task` and `stack`. It is refused with `cluster`,
because that would hold up to 25 Docker follow streams open for minutes. A stack wait holds one
stream per service, up to the existing 25-service cap, and advances the per-service scoped cursor.

**Bounds.**
- A wait holds its streams for minutes, so waits get their own cap: 16 at a time, the same as
  `watch`. A wait's first read takes an ordinary log-read slot, as any read of the Docker daemon
  does, and gives it back before following. A few waiting agents therefore can't block plain
  `get_logs` calls.
- The clock starts when the call does, so the first read comes out of `wait`. A client whose
  timeout equals `wait` still gets its answer. A fractional `wait` rounds up to whole seconds.
- Unlike `watch`, a wait follows the request context. Closing the response stream counts as
  cancellation (Streamable HTTP, 2026-07-28), and a cancelled wait closes its Docker streams.

**Only the tool.** The `cetacean://…/logs` resources share `readLogsImpl`, but they don't take
`wait`. A resource read shouldn't block.

## Not in scope

- A widget for a person watching logs: the existing MCP Apps `logs` widget covers that.
- Annotating the start and end of a job. `add_annotation` and `update_annotation` already do
  that, and an agent can pair them with a wait.

## Left to the builder

- The exact grace period, and whether a stack wait shares one deadline across its streams.
- The wording of the `get_logs` description. It has to make clear that `wait` returns early on a
  match, and that following is a loop of calls with the cursor.
- `docs/mcp.md` and a CHANGELOG entry.
