# One database for what Cetacean knows about a swarm — design

Cetacean keeps state in three files, in three formats, under three versioning rules, and holds a
second copy of each in memory:

| State | What it is | In memory | On disk | Written |
|---|---|---|---|---|
| Cluster resources | a copy of Docker, rebuildable | the cache | `swarm-<id>/snapshot.json` | whole file, after every sync |
| Restart counts, seven days | a record | `RestartTracker` | inside `snapshot.json` | with it |
| Changes and gaps | a record | the ring | `swarm-<id>/cetacean.db` | by a writer following the ring, once a second |
| Annotations | a record | a full copy | `swarm-<id>/cetacean.db` | one transaction per write |
| OAuth grants, consent, clients | a record | maps | `oauth-tokens.json` | whole file, on every change |

The first four belong to a swarm and live in its directory under `storage.data_dir`, which Docker
must name at startup. The OAuth state belongs to the deployment and lives at the root.

Three things are wrong with this.

- **The History is only as deep as memory.** Everything is read from the ring, and the database
  is a copy for the next start. A production cluster recorded 5,378 changes in 34 hours; at that
  rate the default ring of 10,000 reaches back under three days. The record of an incident is gone
  within the week, and restart counts, which promise seven days, need a store of their own to keep
  it.
- **A file doesn't follow what its data is.** Restart counts are a record of failures, stored
  with current state.
- **Every addition is paid for several times.** A new field on a timeline entry touches the
  entry, a migration, the insert, the select and the store's contract suite.
  `2026-12-15-timeline-transitions-design.md` would be the fourth round of that.

This design leaves two sources for a swarm: Docker for the cluster, and that swarm's
`cetacean.db` for everything Cetacean knows about it. The History is read from the database.
Memory holds the copy of Docker, small state that is loaded whole, and views derived from the two;
nothing in memory is where a record lives. The OAuth state stays where it is; see
[The OAuth state](#the-oauth-state).

It supersedes the "Reading" and "Retention" sections of `2026-10-26-timeline-store-design.md`,
which kept reads in memory and named reading from the database as the later change. Its writing,
gaps, coverage, replay epoch and multi-instance rules stand.

## Goals

- The History is kept by age, a month by default, and read from the database.
- Everything Cetacean records about a swarm lives in that swarm's `cetacean.db`. Losing the
  snapshot beside it loses nothing.
- Restart counts are derived from the History and have no store of their own.
- A new field on a timeline entry needs no migration.
- It ships before 1.0, while `2026-10-24-v1-compatibility-design.md` has not yet frozen the
  snapshot's format and `storage.history_entries`.

## Non-goals

- **Reading the cluster from the database.** Docker is its source; the cache and its indexes stay.
- **Moving annotations out of memory.** They are small and capped (`MaxAnnotations` is 10,000),
  loaded whole and written through. They are not what limits anything.
- **Moving the OAuth state into the database.** See [The OAuth state](#the-oauth-state).
- **Translating the filter language to SQL.** See [Reading](#reading).
- **More than one database connection.** The exclusive lock that makes a data directory on NFS
  work allows one. This design lives within it.
- **Moving the snapshot into the database.** See [The snapshot](#the-snapshot).
- **A shared database for several instances.** This removes one obstacle the timeline store
  design lists, reads being in memory, and builds nothing more.
- **The audit log.** It is output an operator ships elsewhere, not state Cetacean reads back.

## Anti-goals

- Recording a change waiting on the disk. `notify` appends to memory and returns, as today.
- A read holding the connection while it writes to the network. A slow client would then stall
  annotation writes and the History's own writer.
- A request that scans the whole History because its filter matches nothing.
- Two definitions of what a filter matches, one in SQL and one in Go.

## Approaches

**Where the History is read from.**

- **A. Memory, with the database as a copy.** Today. Reads are free and need no connection, but
  the History is as deep as the ring, which is bounded at 100,000 because a search that matches
  nothing walks all of it under the lock every append waits on.
- **B. The database (chosen).** Depth costs disk, not memory. The ring shrinks to a list of this
  process's recent entries, for writing and replay; its listing, its per-resource index and the
  restore at startup go, and restart counts become a view over the record. Every listing then
  shares one connection with the writer, which is the risk [Delivery](#delivery) measures first.
- **C. One append-only log, state rebuilt by replay.** The timeline store design rejected JSON
  Lines for the compaction and crash recovery it needs by hand. That still holds.

**What serves the History when persistence is off.**

- **A. The same database, in memory (chosen).** `storage.timeline` off, a swarm Docker could not
  name at startup, or a database another process holds opens SQLite on its in-memory VFS. There
  is one read path and one write path.
- **B. Keep the ring as a fallback.** Then both read paths exist for good, and the one that runs in
  tests is not the one that runs in production.

**How a timeline entry's fields are stored.**

- **A. Columns for what SQL keys on, one document for the rest (chosen).**
- **B. A column per field.** Today's rule. Explicit, and five edits per field.
- **C. The whole entry as one document.** Fewest edits, but retention and every read key on
  `id`, `kind`, `at` and the resource, and the existing rows would need rewriting.

## The rule

Inside a timeline row, a value gets **a column when SQL selects, orders, joins or deletes by it**.
Everything else about an entry goes into its `detail` document.

`cetacean.db` changes between versions in two ways only:

- **Tables** change by additive migrations, as today: new tables, nullable columns, indexes.
- **JSON** inside a row changes by adding keys. A reader ignores a key it doesn't know and treats a
  missing one as empty. A change no reader could ignore takes a new key, never a version number
  that makes a rollback discard the lot.

## The timeline's `detail`

```sql
ALTER TABLE timeline ADD COLUMN detail TEXT;  -- JSON object; NULL when there is none
```

- **What goes in.** Every field added to an entry from now on that the rule gives no column. The
  first are the timeline transitions design's `transitions` and `error`, which take the place of
  the two columns that design proposed.
- **What stays out.** The existing columns stay as they are; an older binary reads them by name.
- **Empty is `NULL`.** A row written before a field existed and a row that has none of it read
  the same.
- **A detail that can't be read is dropped, not fatal.** The entry is returned without it, and the
  failure is logged once per start.
- **The contract suite** gains each detail field as it is added, so another `Store` cannot drop
  one unnoticed.
- **`summary` is retired** (*our call*). Nothing has ever written it, and its OpenAPI example,
  "Image updated to nginx:1.28", describes what transitions now record. The field leaves
  `HistoryEntry`, the OpenAPI schema and the frontend type. The column stays, unused, because an
  older binary's insert names it.

## Reading

### Recording and writing

`notify` appends each entry to a **recent list** in memory and returns. The list keeps the newest
10,000 entries of this process. The writer copies what it has not yet written into the database
once a second, in one transaction with the heartbeat and retention, as it follows the ring today.
The entries still to be written are the **pending** ones; normally that is about a second's
worth. The recorder still owns the ID sequence.

- **An overrun is recorded as a gap.** If writes fail until unwritten entries fall off the list,
  the stretch they covered is recorded as a gap once writing resumes. Today the same overrun is
  retention come early, because the store keeps no more than the ring does. With a month of
  history before it, it would be a hole that incident queries and restart counts read as quiet.
- **Nothing is restored at startup.** The sequence continues past the last ID stored by the size
  of the list, since a crashed process handed out IDs it never wrote.

### Listing

A listing is newest first. Pending entries are newer than every stored one, so a listing is the
pending entries that match, then the stored ones. There is no merge by ID between the two.
Annotations stay in memory and are merged in by ID, as `Cache.Timeline` does now.

- **One definition of a match.** The Go matcher behind `HistoryQuery`, with the filter language's
  predicate and the caller's ACL, decides every entry, pending or stored. SQL only narrows which
  rows are read: by resource, by owning service, by a stack's members, by type, kind, ID cursor
  and time window. Every row SQL returns is checked again in Go, so the two cannot disagree.
- **Pages, never a held connection.** A walk reads a few hundred rows, releases the connection,
  evaluates them, and continues below the last ID it saw. CSV and the feeds stream this way.
- **A budget per request** (*our call*). A walk visits at most 20,000 stored rows, which the
  measurement below puts at 25 ms of the connection on a local disk and under 100 ms in a Linux
  container. A request that reaches the budget answers with what it found and a `next` link that
  resumes below the last row visited, so paging on continues the search and nothing is refused.
- **Indexes** on `(resource_id, id)` and `(service_id, id)` arrive with this change, as the
  timeline store design said they would.

Three reads change what a caller sees (*our calls*):

- **`get_events` reports `total` within the budget.** Today it counts everything the caller may
  read; over a month of history that is a full scan. Past the budget it says the count is a
  lower bound.
- **A CSV download with no `limit` is no longer "everything".** It returns what one budget
  reaches, with a `next` link like any other listing, where today it is everything the ring holds.
  `since` and `until` choose another stretch.
- **`trackingSince` is the oldest entry stored**, read from the database.

### On the recording path

Two lookups read the ring from inside the cache today and must not become database reads there.

- **A removed task the cache has forgotten** takes its replica and service name from its last
  entry. The writer fills these in when it stores the entry, where a query is allowed. Until then,
  at most a second, the pending entry lacks them.
- **The services that left a stack** become a query over stored removals, made by the read that
  needs them.

### Replay

`Last-Event-ID` replay reads the recent list, as it reads the ring today, and never the database.
Its epoch is per process, so nothing older than this process could be replayed anyway. A cursor
the list no longer reaches gets `full_sync`.

Replay needs more than a listing shows. An annotation that was deleted, or edited off a stream's
resource, is replayed from the payload its entry carries in memory; the store holds the
annotations as they are now, not what happened to them. That is why replay stays on the list.

### When persistence is off

`storage.timeline` off opens the same database on SQLite's in-memory VFS. So does a start at
which Docker cannot name the swarm, which today runs "without snapshot or timeline persistence
until restart", and a database that another process holds or that cannot be opened. The History
then behaves as it does on disk and is forgotten at exit. Annotations stay off in that mode,
answering `ANN003`, as today: a note someone wrote must not vanish with the process.

## Retention

- **`storage.history_retention`** (new, default `30d`) deletes entries older than it.
- **`storage.history_entries`** stays and becomes a ceiling on rows, so a crash loop cannot fill
  the disk: default 1,000,000, accepting 10,000 to 10,000,000 (*our call*). It no longer sizes
  anything in memory.
- Whichever is reached first applies. Annotations stay outside both. In memory, the ceiling alone
  applies, at 10,000 rows unless set.

A million rows is on the order of a few hundred megabytes. The docs say so beside the setting.

## Restart counts

`RestartTracker` stays what it is to its readers: an in-memory count per service and hour, and the
recent failures that say a service is flapping. It stops being persisted.

- **The hourly counts are rebuilt at startup** from the stored task entries of the last seven
  days whose `state` transition reached `failed`, `rejected` or `orphaned`, which is what the
  tracker counts live.
- **The recent failures behind "flapping" are not rebuilt.** The first sync fills them from the
  failures Swarm still retains, as it does today, those from the downtime included. They have one
  source, so a failure that is both stored and retained is not counted twice.
- **It needs the timeline transitions design**, whose entries are the first to say a task failed.
- **A full sync must record the failures it finds.** `ReplaceAll` counts a task it finds newly
  failed but records no entry, and the next poll sees nothing change. A count rebuilt from
  entries alone would lose that failure at the next start, so recording it as an entry comes
  first. It also closes the same hole in the History itself.
- **It counts by Docker's time.** The tracker files a failure under `Status.Timestamp`, and an
  entry's own time is when Cetacean saw it. Rebuilt from entry times, failures a poll or a sync
  found together would land in a newer bucket and could read as flapping. The rebuild therefore
  uses the `at` the task's `state` transition carries, and the entry's time only where an entry
  has none.
- **It counts what is stored.** With `storage.history_retention` under seven days, or in memory,
  the counts reach back as far as the History does, and the tracker says since when.
- **`snapshot.json` is written without the counts** from then on.
- **Counts from before the upgrade are not carried over** (*our call*). The tracker reports
  honestly since when it counts, as it does after any start today, and the shortfall is gone
  within a week.

## The OAuth state

`oauth-tokens.json` stays as it is (*our call*). An earlier draft moved it into the database as a
document; three things speak against that.

- **It is not about a swarm.** The database lives in `swarm-<id>/`, and a grant must not vanish
  because the swarm was initialised anew.
- **It must load without Docker.** The swarm's directory is known only once Docker answers at
  startup. Someone signing in while Docker is unreachable is the case the file serves today.
- **A database of its own at the root would hold one document.** The file is that document
  already: loaded whole, replaced whole, written atomically, and under a version rule that an
  added key does not bump.

## The snapshot

`snapshot.json` stays a file and becomes what its name says: a copy of Docker's state to serve
until the first sync finishes. With the restart counts gone it holds nothing Cetacean is the
source of, so deleting it loses nothing.

It does not move into the database. It is megabytes on a large cluster and rewritten after every
sync; in the database it would hold the one connection while it commits, in front of every read.

Whether it should exist at all is [open](#open).

## The database

- **One per swarm**, at `swarm-<id>/cetacean.db`, as today.
- **One connection, one lock, as today.** A second process on the same swarm's directory is
  refused the file. Its History then runs in memory, where today it runs from its ring.

## Where it lives

- **`internal/timeline`** keeps `Store`, which gains the paged read, and the writer, which follows
  the recent list. It opens the database on disk or in memory.
- **`internal/cache`** loses the ring's listing, its index and `Restore`; `History` becomes the
  recorder: the sequence, the recent list and the matcher.
- **`internal/cluster`** reads the timeline through the store, for both transports.

## Compatibility

- The on-disk row of the v1 promise becomes: `cetacean.db` and `oauth-tokens.json` stay readable
  by the next 1.x. `snapshot.json` carries no promise, being a cache.
- An older binary on a newer database keeps working, as the timeline store design requires: it
  leaves `detail` empty and restores the newest entries into its ring.
- **A rollback trims the History.** An older binary keeps the newest `storage.history_entries`
  rows, 10,000 by default, and deletes the rest at its first write. It also refuses to start on a
  configured value above 100,000, its old limit. The changelog says both.
- `storage.history_entries` changes meaning and range, and `storage.history_retention` is new.
  Both are in the changelog under **Changed**; `summary` is under **Removed**.

## Delivery

Each step leaves `main` releasable.

1. **`detail`.** The column, its rules and the retirement of `summary`. It ships with the first
   pull request of the timeline transitions design, which is its first user.
2. **A measurement, before any read moves.** A branch that lists the newest page, one resource's
   entries and a filter that matches nothing, through one connection, against a million rows,
   while the writer commits once a second, on a local disk and on NFS. The read path goes ahead if
   the newest page stays under 10 ms at the 99th percentile on a local disk (*our call*). If it
   does not, this design stops after step 1 and says so.
3. **Reads from the database.** The recent list, the paged read, the in-memory database, the
   budget, the gap on an overrun, retention by age and the three changed reads.
4. **Restart counts from the History.** Needs step 3, the timeline transitions design, and
   entries for the failures a full sync finds.

### The measurement so far

Run with a benchmark that is not yet in the repository and belongs to step 2's branch: a million
rows of the shape a real History has, 261 MB, the indexes above, the store's own connection and
pragmas, and the writer committing five entries and a heartbeat every second. Once on a local disk
on macOS (APFS, SSD) on 22 December 2026, and once in a Linux container on the same machine a day
later, where a commit waits for a real flush.

| Read, 99th percentile | macOS, one reader | macOS, eight at once | Linux, one reader | Linux, eight at once |
|---|---|---|---|---|
| The newest page of 50 | 0.2 ms | 2.9 ms | 2.2 ms | 7.8 ms |
| One service's timeline with its tasks, 50 | 0.3 ms | 4.4 ms | 1.7 ms | 11.5 ms |
| A filter that matches nothing, over 100,000 rows | 128 ms | 1.2 s | 454 ms | 4.2 s |

The writer's commit took 1 ms at the median and 14 ms at worst on macOS, and 8 ms and 149 ms on
Linux. The gate passes on both, with less room on Linux. What the runs show and do not show:

- **A read waits behind a commit.** The slowest newest-page read on Linux took 149 ms, which is
  the slowest commit. That is the price of one connection, paid about once a second.
- **A walk over 100,000 rows is too much to allow.** It holds the connection for up to half a
  second, a page at a time, and eight at once take four seconds each. The budget is therefore
  20,000 rows, a fifth of what was measured.
- **NFS was not measured.** The Linux run was on a container's own filesystem in Docker Desktop's
  virtual machine, not on bare metal.
- **The rows are synthetic** and the matcher was one string comparison; the ACL and the filter
  language's predicate come on top, in Go, outside the connection.

`2026-12-22-structured-filters-design.md` is unaffected: its predicate is a Go function over an
entry and runs in the walk, whichever side the entry comes from. Its second pull request and
step 3 touch the same read path, so one should land before the other starts.

## What changes in the timeline transitions design

Its Storage section stores `transitions` and `error` in `detail` and adds no columns. The three
loose ends found in it, an unreadable value, the leftover `summary` and the contract suite, are
settled here.

## Calls to check

- The History is kept for 30 days and at most a million entries by default.
- A walk stops after 20,000 rows and hands back a link to continue.
- `get_events` gives `total` as a lower bound past that budget.
- An unpaginated CSV download returns one budget's worth, not everything.
- A rollback deletes all but the newest 10,000 entries.
- The read path goes ahead only if the newest page stays under 10 ms at the 99th percentile.
- Restart counts start over once, at the upgrade.
- `summary` leaves the API, although it was documented. No response has ever carried it.
- The OAuth state stays a file at the root of the data directory.
- The snapshot stays a file.

## Open

1. **Whether one connection carries the reads on NFS.** On a local macOS disk and in a Linux
   container it does; see [The measurement so far](#the-measurement-so-far). The same run on NFS
   closes step 2.
2. **Whether `snapshot.json` should go.** It exists to serve something while the first sync runs.
   If that sync takes about a second on a large cluster, the file and `storage.snapshot` can be
   retired and the data directory holds the database alone. This needs the sync measured on a
   real cluster of some size.

## Left to the builder

- The page size of a walk, and whether an index on `(type, id)` earns its place.
- How a read runs without the request's cancellation discarding the connection, which
  `database/sql` does to a cancelled transaction.
- The Go shape of the detail: a struct beside the SQLite store, or one the entry embeds.
- How the `next` link encodes a walk that stopped on its budget.
