# Architecture

Two things only: a map, so you know which package to open, and the traps that
cost someone a day. What a package holds and what its functions are called is in
the code, which cannot go stale; a decision and its reasoning belongs in
`docs/specs/<date>-<feature>-design.md`, which describes a moment and so stays
true. Anything written here in the present tense about a specific function is a
liability — it is the only part of the previous version of this file that rotted.

## Map

### Backend (`internal/`)

| | |
|---|---|
| `auth/` | Five pluggable providers behind one `Provider` interface: none, OIDC, Tailscale, cert, headers |
| `acl/` | Grant-based RBAC. `(resources, audience, permissions)` tuples, additive only, hot-reloaded from file |
| `oauth/` | The OAuth 2.1 authorization server: DCR, CIMD, PKCE, consent, token issuance. MCP is its only consumer today |
| `config/` | Env/flag/TOML parsing. Everything optional |
| `cache/` | The in-memory swarm state, its change-history ring, the restart counter, and the disk snapshot |
| `docker/` | Engine API client and the watcher that keeps the cache current |
| `logs/` | Docker log-frame parsing shared by the REST and MCP transports |
| `api/` | The REST transport: router, handlers, content negotiation, SSE, feeds, CSV |
| `api/problem/`, `api/reqctx/` | RFC 9457 problem details and the error registry; the request values (base path, request ID) they read. Leaves, so `auth`, `sse` and `prometheus` write problems without the transport |
| `api/sse/` | The broadcaster behind every stream |
| `api/sbom/` | The embedded CycloneDX SBOM, projected into the licenses document and notices |
| `api/jgf/`, `api/dot/`, `api/graphml/`, `api/atom/`, `api/jsonfeed/`, `api/linkset/` | Pure serialization, no HTTP |
| `cluster/` | The domain layer both transports share — see the boundary rule below |
| `core/` | The state both transports hold one copy of — cache, version index, pending secret entries, log-read slots, stream lifetime — built once in `main` and passed to `api.NewHandlers` and `mcp.New` |
| `placement/` | Placement-constraint evaluation, a leaf so `cache/` and `cluster/` read constraints alike |
| `quorum/`, `ipam/`, `versions/` | Raft quorum, overlay address-pool use, config/secret rotation versions — leaves so `cluster/` and `recommendations/` read them alike |
| `compose/` | Live specs rendered back as a compose document that redeploys to the same state, not byte-identical to the original |
| `imagecheck/` | Asks registries which digest a tag names now, so a stale deploy is told apart from a current one |
| `mcp/` | The embedded MCP server: tools, resources, prompts, widgets, tracing |
| `mcp/projection/` | What MCP renders that REST does not: resource digests, the impact text a confirmation asks with, cluster status, the timeline |
| `prometheus/`, `prom/` | Query client and proxy; `prom/` is the three result types alone |
| `recommendations/` | The checkers and the engine that schedules them |
| `attestations/` | BuildKit provenance, SBOMs and the Dockerfile layer join, fetched on demand by digest and cached; knows OCI, SLSA and SPDX, not Swarm |
| `query/` | The AIP-160 filter language behind `?query=`, a leaf that knows nothing of Docker; each list's field set lives in `cluster/`. `testdata/cases.json` is a contract with the dashboard's parser |
| `filter/`, `integrations/`, `metrics/`, `version/` | expr-lang filtering for the deprecated `?filter=`, third-party label detection, our own instrumentation, build stamps |
| `spec/` | The requirement registry: what each cited specification requires, the tests claiming it, the mutants they must kill |
| `contract/` | Tests only: invariants every route, MCP tool and resource type must hold, looped over inventories derived from the router, MCP server and OpenAPI spec |

### Frontend (`frontend/src/`)

| | |
|---|---|
| `api/` | Fetch wrapper and the types mirroring the Go JSON |
| `hooks/` | `useSwarmQuery`, `useListPage`, `useDetailResource`, `useResourceStream`, `useAuth` |
| `components/` | `DataTable`, `log/`, `metrics/`, `search/`, and the shared primitives |
| `widgets/` | MCP Apps bundles, a second Vite target — one self-contained HTML file per widget |
| `lib/` | Chart palette, tooltips, shared constants |
| `pages/` | List and detail per resource type, plus search, swarm, topology |

## Boundaries

- A rule both transports must apply lives in `cluster/`. A projection only one of
  them renders does not: MCP's digests, impacts, status and timeline live in
  `mcp/projection/`. Putting a one-sided projection in `cluster/` invites the next
  reader to assume a sharing that does not exist, which is how the topology
  builders drifted.
- A refused write both transports make is classified once, by
  `cluster.ClassifyWrite`, which also decides what of the engine's text a caller
  sees; the transport maps the `WriteError` it returns. REST-only writes (swarm
  settings, stacks, the precondition read) still classify for themselves.
- A write both transports offer is one `cluster.Writes` use case: target, ACL,
  tier, domain rules, Docker, classification. The transports decode, pin a
  version on the context and render. `cluster.Writer` is the only Docker writer
  either holds for them; REST's `DockerWriteClient` adds the writes only it
  offers (node removal, config and secret labels, stacks).
- **A service section is judged inside the writer**, against the spec Docker
  returned: `Writes.CheckedChange` runs every spec rule on the before and after.
  Judging the cache instead needs a version pin to stay honest; REST-only
  sections (networks, endpoint mode) wrap their change in it too.
- Dashboard affordances gate on what the server computed, never on a client-side
  reading of the policy: a resource's own writes on its `Allow`, a sub-resource's
  on the parent's `rel="edit"` link to it.
- Widgets read data only through MCP tools, never Cetacean's HTTP API, so every
  read stays on the ACL-checked path.

## Traps

Each of these looks like a simplification and is not.

- **Proxy trust is decided once, at the edge**, on the address the connection
  actually came from, and carried in the request context. Re-deriving it
  downstream reads `RemoteAddr` *after* it has been rewritten to whatever the
  proxy named — which broke headers mode behind every proxy. The composed
  behaviour is covered in `internal/api/auth_proxy_test.go`, not in the provider
  tests, which is where it hid.
- **The cache generation is not the history sequence.** `History.Count` does not
  advance for a sync event, because a resync is not a list of changes a client
  can replay — and `ReplaceAll` replaces every resource map behind exactly one of
  those. `Cache.Generation` is the separate counter that does, and it is what
  anything caching a response must key on.
- **A validator derived from the generation is only as correct as its inputs.**
  Hashing a body is correct by construction; `derivedETag` is not. Every list is
  ACL-filtered per identity and the policy is reloaded at runtime, so a key
  missing the caller's grants or the policy generation hands one caller a 304 for
  another's data. Add an input to a response and it goes in the key first;
  `TestDerivedETagVaries` fails when one stops mattering.
- **`ResourceMap.Each` yields under the read lock.** Nothing in the loop may call
  back into the cache: Go's `RWMutex` is not re-entrant for readers, so a writer
  arriving between two `RLock`s wedges the second. Search collects what matches
  and enriches afterwards for exactly this reason. `List` sorts after releasing
  the lock and `Each` deliberately does not: a scan reading values straight from
  the map holds it for the whole yield regardless, so hoisting the sort out would
  buy a sliver of the hold and cost the snapshot the scan reports on.
- **A path ending `.json` never reaches the mux.** `negotiate` strips a known extension and
  rewrites the path before routing, so the SPA fallback answers it. That is why the JWK Set
  is served at `/oauth/jwks` rather than the conventional `/.well-known/jwks.json`.
- **Docker ignores the `since` option for service logs.** Every caller offering a
  cursor must filter after parsing, which is why one function owns that and no
  caller does it itself.
- **A nil pointer in a non-nil interface is not nil.** The Prometheus client and
  the OAuth server are both optional, so `main.go` guards each assignment rather
  than assigning and nil-checking later. For the OAuth one the cost is worse than
  a wrong answer: an armed `bearerAuth` panics on every `/mcp` request.
- **An empty Prometheus result cannot distinguish an idle service from a cluster
  with no cAdvisor.** Metrics answers probe for the exporter before reporting
  zero, because a recommendation that stops on "no usage" would otherwise fire on
  a missing exporter.
- **MCP tools never take raw PromQL.** The label selector would be the caller's,
  so the call could not be ACL-checked at all.
- **mcp-go does not recover panics on the path our converging tools take.** That
  goroutine runs after the HTTP response is written, past the API's own recovery
  middleware, so the server option that installs recovery is the only thing
  between a panic in a mutation and a dead process.
- **A 2025-11-25 request runs on mcp-go's session path with an empty session
  ID**, which every legacy caller shares. Anything mcp-go scopes by session —
  `tasks/list`, say — is scoped to nobody, so the protocol gate refuses it.
  `WithStateful(false)` is not stateless: it still mints session IDs.
- **mcp-go only cleans up a task when the client supplied a TTL**, so a hook
  fills one in; without it every mutation leaks a result for the process
  lifetime.
- **mcp-go isolates tasks by session, and a stateless request has none**, so
  ownership by identity is tracked beside it; without that, any caller holding
  a task ID could read or cancel it.
- **The task wait detaches the context**, because mcp-go runs the task on a
  goroutine holding the already-cancelled request context. A cancel therefore
  cannot interrupt the wait; the timeout is the real bound.
- **A tool has one output schema whatever its arguments.** A `raw` mode must add
  records *beside* the normal result, never replace it, or a strict client
  rejects the very call that asked for them.
- **Hosts disagree about where UI metadata lives**, so both the flat and the
  nested `_meta` keys are written.
- **The browser retries an SSE transport error itself but gives up forever on a
  non-2xx** — which is what every capped stream answers with. Reopening is
  therefore conditional on the connection being closed, not on any error. The log
  tail does not use `EventSource` at all, because it cannot see a 429's status or
  `Retry-After`.
- **One widget per Vite invocation.** Single-file output turns off code
  splitting, and Rolldown rejects that for a build with more than one input.
- **A widget must create exactly one host object and share it** — each one runs
  its own handshake. The tool arguments arrive as a notification that must be
  subscribed to *before* the handshake, or it is missed.
- **`DataTable` auto-loads the next page** from an observer sentinel whenever
  more remain, so a collection's `total` and its loaded items must never drift
  apart.
- **In widget tests use vitest's `vi.waitFor`, not React Testing Library's** —
  RTL cannot see fake timers and hangs until the test times out. React Flow draws
  an edge only once both endpoints are measured, which jsdom never does, so edge
  assertions belong in the layout unit test.
- **Attestation answers about content never expire; failures do.** Everything
  under a digest is immutable, "no attestations" and unparseable content
  included, so only `private`, `missing` (an hour) and `unavailable` (a minute)
  are retried. SBOMs have their own budget so they cannot evict images. A nil
  `attestations.Store` is the feature switched off and reports `disabled`.

- **The timeline writer follows the history ring; it is never fed from
  `notify`.** A channel there would either block recording on the disk or drop
  entries. IDs are the recorder's, never SQLite's, and the store is opened and
  restored before the watcher starts, so no `Append` precedes the restore.
  A gap goes through `Cache.RecordGap`, so through `notify`, from the writer
  goroutine once coverage opens, never from a listener. A gap names no
  resource: it passes every resource filter and every read check, and the
  resource index merges it in from the empty ID.
- **The ring's annotation items are never listed or persisted by the writer.**
  They exist for SSE and replay; the annotation tables and the cache's index
  hold the state, and lists read the index. A write commits synchronously under
  `notifyMu`, which is what makes `Count() + 1` the ID its item gets, so the
  restore counter takes `annotations.version` as well as `timeline.id`. The
  commit goes straight to the store, not through the writer goroutine: that
  goroutine records gaps through `notify`, so waiting on it under `notifyMu`
  deadlocks. The store is held (`BeginAnnotation`) before `notifyMu` is taken,
  so only the write's own commit runs under it. The order is the store, then
  `notifyMu`: nothing may wait for the store's connection while holding it.
  Listeners hear the write through `dispatch`, not `notify`, with the
  `Annotation` as `Resource` (as it was, on a remove); the item keeps that
  copy, the one payload SSE replay sends. Annotation events are read-checked by
  `AnnotationCaller.MayRead`, not `CanReadEvent`, and MCP ignores them.

## Details that bite

- Config data comes back base64-encoded from the Docker SDK; the frontend decodes it.
- SSE connection caps answer 429 with `Retry-After`, not 503.
- `?limit=0` on search returns up to 1000 per type; the default is 3.
- pprof is opt-in and registered without a method prefix, so `go tool pprof` can POST.

## Supply chain

The SBOM and attribution files are committed and embedded in the binary. CI
regenerates them on every pull request and commits the result back to the branch
**with a GitHub App token**, never `GITHUB_TOKEN`: a commit authored with
`GITHUB_TOKEN` raises no event, so the run that would put the branch's required
checks on the new head never starts, and the PR sits blocked on checks that
passed one commit earlier. The App's commit triggers CI like anyone else's.

Two kinds of PR are reported on rather than written to. A fork's token is
read-only. A Dependabot PR could be written to but must not: Dependabot stops
updating any branch carrying a commit it did not author, and the frontend groups
share one lockfile, so a rebase is exactly what they need in any week both have
updates. Those merge with the SBOM stale, and the push-to-`main` run opens a
repair PR. So `main` may carry a stale SBOM briefly, which is why a release tag
is gated on the committed SBOM matching its manifests.
