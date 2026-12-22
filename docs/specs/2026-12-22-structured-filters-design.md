# One filter language everywhere — design

Tracks [#605](https://github.com/Radiergummi/cetacean/issues/605).

Cetacean filters in four unrelated ways today. Resource lists take `search` (a substring of the
name) and `filter` (an expr-lang expression). History and Annotations take `tag`, `author`, `kind`
and `matchAny`. MCP `find` takes `state`, `stack`, `node`, `image` and `label`. The dashboard has a
plain text box per page, a few segmented controls, and `#tag` chips on two pages. Someone who
learns one of these has learned nothing about the others, and an agent has to be told each.

This design replaces all of them with one language, the filter syntax of
[AIP-160](https://google.aip.dev/160), carried by one parameter, `query`. People type it into one input
component; the REST API, its feeds and CSV, and MCP read the same string the same way.

```
stack:webshop -state:running                  tasks in webshop that aren't running
state:failed OR state:rejected exit_code>0    (failed OR rejected) AND a non-zero exit
image:"nginx:1.25" web                        image holds "nginx:1.25", name holds "web"
kind:annotation tag:deploy author:alice       on the History
```

## Goals

- One grammar for every resource list, History, Annotations and `/search`, in every representation
  and over both transports.
- A query that names something that doesn't exist is refused and says what is wrong. It never
  quietly returns nothing.
- The dashboard helps while typing: it tints what it recognised, completes field names and values,
  and flags a mistake before the request is sent.
- Every existing call keeps working, with one exception named under [Compatibility](#compatibility).

## Non-goals

- Removing `filter`, `search` or the other deprecated parameters. They are deprecated here and
  removed later.
- Saved searches.
- Queries for logs or PromQL. Those keep their own editors.
- Filtering the event streams. `/events?types=` stays as it is.
- Sorting inside the language. `sort` and `dir` stay parameters.
- Relative times such as "the last hour". `since` and `until` already take them on the History.
- Functions and regular expressions. The grammar has function calls; no function is declared.
- The boxes that filter data already in the browser: Licenses, the SBOM and Dockerfile pages, a
  secret's entries. They keep the plain `SearchInput`.

## Anti-goals

These would make the work a failure even if every test passed:

- The dashboard and the server reading the same query differently.
- A filter revealing that a resource exists to a caller who may not read it.
- A query that can stall the server.

## Decisions

Moritz decided these in the design conversation; they are fixed.

1. **One language everywhere, and `filter` is deprecated.** The new language does not sit beside
   expr-lang; it replaces it.
2. **The language is AIP-160.** A field that doesn't exist is an error, as the standard asks, and a
   value holding a colon needs quotes.
3. **`query` carries it on every endpoint**, spelled out as parameters here are. MCP `find`'s
   existing `query` argument becomes the language, which is the one breaking change.
4. **The dashboard shows conditions as tinted text**, not as removable chips.
5. **Cetacean has its own parser**, written from the official grammar, on the server and in the
   dashboard.

Everything else in this document is a proposal made during that conversation or a call made while
writing it. The calls that change what a user sees are listed under [Calls to check](#calls-to-check).

## Approaches

**Which language.**

- **A. AIP-160 (chosen).** A published standard with an EBNF grammar. It has AND, OR, NOT,
  parentheses and comparisons, so it can replace `filter` as well as serve a search box. Spaces
  around operators are optional, so `stack:webshop` and `exit_code>0` read as GitHub-style
  conditions.
- **B. A small grammar of our own in the GitHub style.** Enough for a search box, with a comma for
  "any of". It has no OR across fields, so `filter` would have to stay beside it for good.
- **C. Lucene query syntax.** The origin of `field:value`, but no library covers Go and TypeScript
  alike, and its parsers treat half-typed input as a syntax error.

**How it is parsed.**

- **A. Our own parser in Go and in TypeScript, from the official grammar (chosen).** Hyphenated
  names, IDs and dates stay unquoted, as the grammar allows. Positions and messages are ours, which
  the dashboard needs. The cost is that conformance is ours to keep.
- **B. `go.einride.tech/aip/filtering` on the server.** Maintained, and its protobuf dependencies
  are already in `go.mod`. But its lexer ends a word at every `-` and reads a word starting with a
  digit as a number, so `name:web-frontend` and an ID like `0abc12` need quotes. Its checker also
  rejects a bare word, so free text needs a checker of our own regardless.
- **C. einride's parser translated into expr-lang.** Quickest for the resource lists, but it builds
  the new language on the library being retired, and the History has no expr-lang environment.

**One parser or two.** Moritz noted that an own parser lets the dashboard ship the same one. This
design reads that as the same grammar and the same behaviour, implemented twice and held together
by shared cases (below). Two ways to ship literally one implementation were considered and not
taken: compiling the Go parser to WebAssembly adds megabytes and an asynchronous load to a box that
must answer each keystroke, and generating both parsers from one grammar file (ANTLR) adds a
runtime to each side and a code generator to the build, and recovers poorly from half-typed input.

**How conditions look in the box.** Tinted text was chosen over chips. Chips fit a syntax of
independent conditions; with OR and parentheses some of the query could not be a chip, and the box
would behave two ways.

## The language

The grammar is AIP-160's [EBNF](https://google.aip.dev/assets/misc/ebnf-filtering.txt), unchanged.
Where the standard leaves a choice, Cetacean makes these, and documents each in `docs/api.md` as
the standard requires:

- **Words.** A word (the grammar's `TEXT`) is any run of characters other than whitespace, quotes
  and `. ( ) , : = < > !`. A `-` negates only at the start of a term; inside a word it is a
  character. A word starting with a digit is a word; the field's type decides whether it is a
  number.
- **Sequences.** Terms separated by whitespace are ANDed. Matching is exact, never ranked.
- **Precedence.** OR binds tighter than AND, as the standard says: `a b OR c` is `a AND (b OR c)`.
- **Dotted values.** An unquoted value with dots, such as `1.25`, is read as the text typed.
- **Case.** Every comparison of text ignores case. Keywords `AND`, `OR` and `NOT` are upper case.
- **Limits.** A query is at most 1,000 characters, 50 conditions and 10 levels of parentheses.

Each field has one of these types, and the type decides what an operator means:

| Type | `:` | `=` and `!=` | `<` `<=` `>` `>=` |
|---|---|---|---|
| text | contains; an unquoted leading or trailing `*` is a wildcard, as with `=` | equal; a leading or trailing `*` in the value is a wildcard | refused |
| keyword (a fixed set of values) | equal | equal; a value outside the set is refused | refused |
| number | equal | equal | compared |
| time | refused | equal | compared; the value is an RFC 3339 timestamp or a date, read as midnight UTC |
| boolean | equal | equal | refused |
| list of text, such as `tag` | has this member; `tag:*` means not empty | refused | refused |
| map of text, such as `label` | `label:key` means the key is present | refused on the map itself | refused |

A map's entries are reached by a dot. Everything after the first dot is the key, so a Docker label
needs no quotes: `label.com.docker.stack.namespace = webshop`, `label.traefik.enable:*`.

**Bare words** are free text. Each endpoint matches them against what its text search matched
before. Every bare word must match, and a quoted string is one phrase.

| Endpoint | A bare word matches |
|---|---|
| Resource lists | the name |
| Tasks | the name a task's row shows, `<service>.<slot>`; `/tasks` had no text search before |
| History, Annotations | everything a row shows |
| `/search` | the name, image and labels |
| Feeds | an entry's title |

**A reference field** (`service` and `node` on tasks, `service` on ports) matches the name of the
resource referred to, or its full ID.

**Refusals.** A query is refused with `400` when it doesn't parse, names a field the endpoint
doesn't have, uses an operator the field's type refuses, gives a value of the wrong type, or calls a
function. The existing codes are reused with wider meaning: `FLT001` too long or too many
conditions, `FLT002` invalid, `FLT004` too expensive. The problem document gains `parameter`,
`offset` and `length`, naming where in the query the problem is, and the detail names the nearest
field when one is misspelled.

## Fields

The fields `filter` documents today carry over under the same names. Additions are marked.

| Endpoint | Fields |
|---|---|
| Nodes | `id`, `name`, `state`, `role`, `availability`, `label`* |
| Services | `id`, `name`, `image`, `mode`, `stack`, `state`*, `label`* |
| Tasks | `id`, `name`*, `state`, `desired_state`, `image`, `exit_code`, `error`, `service`, `node`, `slot`, `stack`*, `label`*, `active`* |
| Stacks | `name`, `services`, `configs`, `secrets`, `networks`, `volumes` |
| Configs, Secrets | `id`, `name`, `stack`*, `label`*, `created`*, `updated`* |
| Networks | `id`, `name`, `driver`, `scope`, `stack`*, `label`* |
| Volumes | `name`, `driver`, `scope`, `stack`*, `label`* |
| Ports | `published`, `target`, `protocol`, `mode`, `service`, `stack`, `nodes` |
| History | `type`, `kind`, `action`, `name`, `author`, `tag`, `time` |
| Annotations | `tag`, `author`, `text`, `time`, `updated` |
| `/search` | `type`, and any field of the types being searched |

- `state` on a service is the derived state the dashboard and MCP `find` already show.
- `name` on a task is `<service>.<slot>`, and `label` is its container labels, which is what MCP
  `find`'s `label` reads for a task today.
- `active` on a task is true unless the task is desired to be shut down and has reached a terminal
  state. It is what the task list shows by default today.
- `service` and `node` on tasks change meaning from `filter`: there they compare IDs; here they are
  reference fields.
- `author` on the History is who wrote an annotation or made a change, as the `author` parameter
  is today.
- `time` is the entry's timestamp. `since` and `until` remain the way to bound a walk; a `time`
  condition is evaluated per entry.

**What a History field means per kind of entry.** The History lists changes, annotations and gaps,
and they don't share fields. The rules below keep what the parameters do today.

| Field | Change | Annotation | Gap |
|---|---|---|---|
| `kind` | `change` | `annotation` | `gap` |
| `type`, `name` | the resource changed | any resource it names; unknown when it names none | unknown |
| `action` | its action | empty | unknown |
| `author` | who made it | who wrote it | unknown |
| `tag` | empty | its tags | unknown |
| `time` | its timestamp | its timestamp | its start |

- **Empty** means no condition on the field matches, so its negation does: `tag:deploy` leaves
  changes out, as the `tag` parameter does, and `-tag:deploy` lists them all.
- **Unknown** means the entry is listed unless the query is definitely false for it. A gap is
  therefore kept by `tag:deploy` and by `-tag:deploy`, and dropped by `kind:change`. An annotation
  that names no resource is about the whole cluster, so `type:service` keeps it, as the `type`
  parameter does, and so does `-type:service`.

**Feeds.** An Atom or JSON Feed is a view of the History, whichever endpoint links it: a resource
list's feed is that type's changes, and the search feed is the changes whose title matches. `query` on
a feed is therefore read with the History's fields. A query the list accepts and the History
doesn't, such as `state:running`, is refused on the feed, and a response links its feed with the
query only when the feed would accept it. List feeds read no filter at all today.

**`/search`.** The query is evaluated per resource type against that type's fields. A type that
lacks a field the query names is left out. If that leaves no type, the query is refused. `type`
narrows which types are searched.

## Server

- **`internal/query`** is the language: lexer, parser, syntax tree, checker and evaluation. It knows
  nothing about Docker. A caller gives it a field set and gets a predicate.
- **`internal/cluster`** holds the field set of each endpoint and applies a query to a list, the
  timeline and the search, since both transports must do so alike.
- **`internal/filter`** (expr-lang) is frozen. It serves the deprecated `filter` until that is
  removed, and goes with it.
- **Where it runs.** After the ACL filter, as `search` and `filter` do now, so a query sees only
  what the caller may read. On the History the predicate runs inside the walk, with the existing
  window and cursor pushed down as before.
- **Cost.** With no regular expressions and no string building, a condition costs what its field's
  size costs. The limits above bound the query, and evaluation over a list stops with `FLT004` when
  the request's budget runs out, as `filter` does. Compiled queries are cached per endpoint.
- **The field list is served.** `GET /api/filters` returns, per endpoint, each field's name, type,
  values (for a keyword) and a one-line description. The dashboard's completion, the docs table and
  an MCP resource all read it, so there is one list.
- **The standard is registered.** AIP-160 goes into `internal/spec/registry/` as a new family, each
  requirement claimed by a test or deferred with its reason, as the registry asks of any cited
  specification.

## Parameters

| Parameter | Where | Becomes |
|---|---|---|
| `query` | resource lists, `/history`, `/annotations`, `/search`, feeds | new |
| `search` | resource lists, `/history`, `/annotations` | deprecated; keeps its exact meaning, as plain text that is never parsed |
| `q` | `/search` and its feeds | deprecated; keeps its exact meaning, as plain text |
| `filter` | resource lists | deprecated; unchanged |
| `tag`, `author`, `kind`, `matchAny` | `/history`, `/annotations` | deprecated; unchanged |
| `type`, `resourceId`, `tasks`, `since`, `until`, `before`, `limit`, `offset`, `sort`, `dir` | as today | stay |

Deprecated and new parameters given together are ANDed.

Deprecation follows `2026-10-24-v1-compatibility-design.md`: a response to a request that used a
deprecated parameter carries `Deprecation` and a `Link` with `rel="deprecation"`, OpenAPI marks the
parameter `deprecated: true`, and the changelog lists it under **Deprecated**. This is the first
deprecation to ship, so RFC 9745 moves from `unregistered.yaml` into the registry, as that design
says it should. The parameters keep working for at least two minor releases.

`/search` needs `query` or `q`. The OpenSearch description's templates move to `query`, so a
search from the address bar reads the language; a keyword a browser saved earlier keeps sending
`q` and keeps working.

**MCP.** `find`'s `query` becomes the language, and `get_events` gains a `query`. `find`'s `state`,
`stack`, `node`, `image` and `label`, and `get_events`'s `search`, `kinds`, `tags`, `matchAny` and
`authors`, are deprecated and still accepted with their present meaning. The tool descriptions
show the syntax in a line and point at the field list, and the prompts that call `find` are
checked against it.

**`/annotations/tags`** is untouched. Its `q` is the start of a tag, not a filter over resources,
and tag completion depends on it. A tag's `@id` stays `/annotations?tag=<tag>`; it has to change
when `tag` is removed, not before.

## Compatibility

One existing call can start failing: **MCP `find` with a colon or an operator in `query`.**
`query: "nginx:1.25"` matched image references before; now it names a field `nginx` and is
refused, and the refusal says to quote the value. The changelog marks it **Breaking**. The break
sits here because an agent reads the tool's description every session and can act on a refusal,
where a bookmark or a script calling `/search` could not. Every REST call behaves as before,
because `search` and `q` keep their meaning and `query` is new there.

## Dashboard

```
┌───────────────────────────────────────────────────────────┐
│ 🔍 stack:webshop -state:running exit_code>0 web▏          │
└───────────────────────────────────────────────────────────┘
  ┌──────────────────────────────┐
  │ state:      task state       │
  │ stack:      stack name       │
  │ service:    service          │
  │ exit_code   number           │
  └──────────────────────────────┘
```

- **One component**, `QueryInput`, replaces `SearchInput` and `TagSearch` on the resource lists,
  History, Annotations and the search page. It is a native text input with a tinted layer behind
  it; no editor library is added.
- **The parser** lives in the dashboard as TypeScript. Unlike the server's it never fails: for any
  input it returns what it understood, with positions, and a list of problems. The tinting, the
  completion and the flags all read that.
- **Completion** offers the page's fields, then a field's values: a keyword's set from the field
  list, and tags and stack names from the cluster.
- **Problems are flagged while typing**, under the box. An unknown field names the nearest one and
  offers to search for the text instead, which quotes it. A query with a problem is not sent, and
  the list keeps its last results.
- **The URL holds the query in `query`**, the parameter the page's JSON takes at the same address.
  Links carrying the old `q`, `tag`, `matchAny`, `kind`, `type`, `author` or `state` parameters are
  folded into `query` on arrival, an old `q` as the plain text it was.
- **Page controls write into the query.** The type and kind controls on the History, "Mine" on
  Annotations and the state control on Tasks add, replace or remove one top-level condition. A
  control shows a selection only when the query holds exactly its condition at the top level.
- **A page can have a default query.** The task list's is `active:true`, shown in the box, where
  today the same default is applied out of sight. Clearing the box lists every task.
- **`#deploy`** stays as shorthand and becomes `tag:deploy`. The "any tag" toggle goes; OR says it.
- **The command palette** sends what is typed to `/search` and tints it, but opens no completion
  list, because its list is the results.
- **The demo build** answers `query` in the browser, as it answers `search` today.

## Keeping the two parsers the same

One file of cases, under `internal/query/testdata/`, is read by the Go tests and by Vitest. Each
case is a query and either the tree it parses to, written in one canonical text form, or the
offset where it stops parsing. It is seeded with every example in AIP-160 and its EBNF, and each
choice under [The language](#the-language) has cases of its own. A change to either parser that
the other doesn't follow fails that parser's suite.

## Delivery

Four pull requests, each leaving `main` releasable:

1. The language, the shared cases, the field sets, `query` on the resource lists as JSON and CSV,
   `GET /api/filters`, the deprecation of `filter` and `search`, and the registry entries.
2. `query` on `/history`, `/annotations`, `/search` and every feed, and the deprecation of `q`,
   `tag`, `author`, `kind` and `matchAny`.
3. MCP: `find` and `get_events`.
4. The dashboard: the TypeScript parser, `QueryInput`, the pages, the folded links and the demo.

Each updates `docs/api.md`, `docs/mcp-tools.mdx` or `docs/dashboard.md`, `api/openapi.yaml` and
`CHANGELOG.md` for what it ships.

## Calls to check

Made while writing, and worth a look because a user will see them:

- `search` stays plain text and is never parsed, so no existing list or History call can break.
- The OpenSearch templates move to `query`, so an address-bar search reads the language.
- A feed reads `query` with the History's fields, and refuses a query only the list understands.
- A bare word on the task list matches `<service>.<slot>`.
- An annotation naming no resource is kept by `type:service` and by `-type:service` alike.
- All text comparison ignores case, keywords included, where AIP-160 expects enum values to match
  case.
- `service` and `node` on tasks match names as well as IDs.
- Labels are `label.<key>` with the whole remainder as the key.
- The task list shows its default, `active:true`, in the box.
- The "any tag" toggle is removed in favour of OR.
- `FLT001`, `FLT002` and `FLT004` are reused, not joined by new codes.
- Ordering comparisons on text are refused, where AIP-160 says a service should offer them.

## Left to the builder

- The canonical text form of a tree in the cases file.
- How a compiled query is cached, and where the History walk checks its budget.
- Which further values completion offers beyond keyword sets, tags and stack names.
- How much of the language the demo build evaluates; bare words and single conditions are the
  floor.
- Whether the History's link to Annotations carries the whole query or only its tag conditions.
