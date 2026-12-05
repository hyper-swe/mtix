# mtix Sync Protocol — for contributors and auditors

> Companion to [SYNC-DESIGN.md](SYNC-DESIGN.md) (architectural overview)
> and [SECURITY-MODEL.md](SECURITY-MODEL.md) (trust contract). Read those
> first if you are new to the sync layer.

This document is the protocol-level specification of the FR-18 BYO
Postgres sync hub. It is aimed at people reading
`internal/store/postgres/transport/*.go`,
`internal/store/sqlite/sync_*.go`, or `internal/sync/validator/`. If you
are a USER trying to sync your team's projects, read
[USERMANUAL.md](../USERMANUAL.md) → Team collaboration with sync.

## Event model

Every mutation to the local SQLite store emits a `sync_event` row.
Events are append-only on both the local store and the hub.

### Schema (high level)

```
sync_events
  event_id              TEXT PRIMARY KEY      -- UUID v7
  project_prefix        TEXT                  -- e.g. "MTIX"
  node_id               TEXT                  -- e.g. "MTIX-15.11"
  op_type               TEXT                  -- one of 12 values, see below
  payload               JSONB                 -- op-specific shape
  wall_clock_ts         BIGINT                -- Unix millis (UTC)
  lamport_clock         BIGINT                -- monotonic per CLI
  vector_clock          JSONB                 -- {authorID: int64, ...}
  author_id             TEXT                  -- logical actor; defaults to "cli"
  author_machine_hash   TEXT                  -- 16-char hex per machine
  sync_status           TEXT                  -- pending | pushed (local only)
  created_at            TIMESTAMPTZ           -- when emitted
```

### `op_type` (12 values)

| op_type           | Triggering CLI command                       |
|-------------------|----------------------------------------------|
| `create_node`     | `mtix create`                                |
| `update_field`    | `mtix update --title/--description/...`      |
| `set_acceptance`  | `mtix update --acceptance`                   |
| `set_prompt`      | `mtix prompt`                                |
| `transition`      | `mtix done` / `defer` / `reopen` / etc.      |
| `claim`           | `mtix claim`                                 |
| `unclaim`         | `mtix unclaim`                               |
| `cancel`          | `mtix cancel`                                |
| `delete`          | `mtix delete`                                |
| `undelete`        | `mtix undelete`                              |
| `link_dep`        | `mtix dep add`                               |
| `unlink_dep`      | `mtix dep remove`                            |
| `annotate`        | `mtix annotate` / `mtix comment`             |

Each payload is validated against an op-specific schema by the
pre-flight validator (`internal/sync/validator`) before any PG
round-trip. Validator caps (FR-18.7):

- `MaxPayloadBytes` = 64 KiB
- `MaxPayloadNestingDepth` = 16
- `MaxLamportClock` = 2^53 (strict <)
- `MaxVectorClockEntries` = 100
- `MaxVectorClockValue` = 2^53 (strict <)
- `FutureTimestampGrace` = 5 minutes (events stamped further in the
  future are rejected as clock skew)
- `PastTimestampWarn` = 90 days (events older than this are still
  accepted but produce a stale-timestamp warning)

## ID generation

- `event_id` is UUID v7 (`internal/sync/clock.NewEventID`). Time-ordered
  and PK-friendly. Conflict-free across replicas by construction (random
  tail).
- `author_machine_hash` is a 16-char hex digest derived from
  `os.Hostname()` plus a stable per-machine salt
  (`internal/sync/clock.MachineHash`). Stable across CLI restarts on the
  same machine.

## Clock advancement (per CLI)

On emit:

1. `bumpLamport` reads `meta.sync.lamport`, increments, persists, returns
   the new value as the event's `lamport_clock`.
2. `bumpAndPersistVectorClock` reads `meta.sync.vector_clock`, calls
   `VectorClock.Bump(authorID)`, prunes the result to
   `MaxVectorClockEntries` (see [Vector-clock size cap](#vector-clock-size-cap)),
   validates it, persists, returns the new VC.

On apply (incoming events from pull):

0. Before the apply, pull refuses an event stamped more than
   `sync.max_lamport_jump` above `meta.sync.lamport` (default 2^32) and
   quarantines it (see [Quarantine](#quarantine)), so no single event
   can carry the clock toward the FR-18.7 overflow guard.
1. `advanceLamport` writes `meta.sync.lamport = max(current, incoming)`.
2. `mergeVectorClock` takes the per-author max of the local VC and the
   incoming VC, then prunes the result to `MaxVectorClockEntries`.

#### Vector-clock size cap

A local write never fails because of the vector clock's size. The hub
accepts at most `MaxVectorClockEntries` (100) entries, so the local clock
is bounded before it is stored or emitted, on emit and on apply alike
(`VectorClock.Prune`). When more authors are known, the entries with the
smallest counters are dropped first, ties by author id (larger id first),
so the result is deterministic; every author this replica has emitted
under, and the default local author, are never dropped, so their counters
never reset and a new event never compares as older than that author's own
earlier events. A dropped author reads as 0, so **conflict detection degrades for
pruned authors**: two events may be logged as concurrent, or compared as
equal, where an exact clock would have ordered them. Convergence does not
depend on the vector clock: the winner is always chosen by LWW (Lamport,
wall clock, machine hash, see SYNC-DESIGN section 8.2). The database's first
prune logs one warning, through the store's logger, and records the time in
`meta` (`sync.vc_pruned_first_at`); later prunes are silent, so the warning is
once per database, not once per command; events emitted afterwards pass hub validation.
If more than 100 authors have emitted from one replica, the smallest of
them are dropped too, as the cap is absolute.

The combination guarantees that locally-emitted events always have a
lamport higher than any previously-applied event from the same author —
the bedrock of causal ordering.

## LWW resolution (apply time)

When `IdempotentApply` encounters an event for `(node_id, field_key)`
that already has a prior event:

```
prior = highest-lamport event for (node_id, field_key) in sync_events
incoming wins iff (lamport, wall_clock_ts, author_machine_hash) >LEX prior
                  with author_machine_hash ascending (lower wins)
```

The comparator is total — there is always exactly one winner. Apply-time
LWW is the load-bearing convergence mechanism; the hub-side
`sync_conflicts` table is a best-effort audit log, NOT the resolution
authority. See [SECURITY-MODEL.md → Known audit-trail
limitation](SECURITY-MODEL.md#known-audit-trail-limitation-same-authorid-conflicts)
for the same-authorID tradeoff.

`field_key` is the LWW grouping key (`fieldKeyForLWW` in `sync_apply.go`):

- `update_field:<field_name>` for `update_field` events
- `set_acceptance:acceptance` for `set_acceptance`
- `set_prompt:prompt` for `set_prompt`
- `""` for every other op

Workflow events have their own last-writer-wins rule, described next.
The remaining ops have their own semantics: delete is monotonic,
comments are append-only and dependency edges are idempotent.

### Workflow events: last-writer-wins at ingest

`claim`, `unclaim`, `transition_status` and `defer` all write one piece
of per-node state, the node's workflow state (status, and the assignee,
agent state, `closed_at` and related columns that go with it). They are
resolved per node, not per field:

```
key(e)  = (lamport_clock, event_id)
held    = the well-formed workflow event with the highest key in the
          local sync_events log for the same node (own events and
          mirrored foreign events, winners and losers), excluding e
          and every malformed event (see the residual list below)
e wins  iff there is no held event, or key(e) > key(held):
          the higher lamport_clock wins;
          on a tie, the higher event_id wins (byte-string compare)
```

The node is matched by `uid` when the event carries one, else by
`node_id`, exactly as field LWW scopes its history. Event ids are
unique, so the order is total: every replica that holds the same
workflow events for a node ends on the same winner, whatever order
they arrived in. This covers every way an old workflow event can reach
a replica after a newer one: a replayed own event (even one the
own-event rule below cannot recognize, such as after restoring the
local store from a backup), a late or out-of-order delivery, and a
teammate's concurrent claim or status change.

- **A winning event** writes exactly the columns its local mutation
  writes, with values taken from the event. The single table of those
  columns is `workflowWinnerTable` in
  `internal/store/sqlite/sync_workflow_winner.go`. `closed_at` is
  written by every row: for a terminal status (`done`, `cancelled`,
  `invalidated`) it is the winning event's `wall_clock_ts` as RFC 3339
  in whole seconds (milliseconds truncated), never the apply time;
  for any other status it is cleared.
  `updated_at` is the later of its stored value and the winning event's
  time in whole seconds (ADR-006 I1: it only moves forward, so arrival
  order does not matter); an event time outside years 1 to 9999 uses the apply
  time for both.
- **A losing event** is still mirrored into `sync_events`, its clocks
  are merged and it is recorded in `applied_events`, so a re-pull is a
  no-op. It changes no node column and writes **no** `sync_conflicts`
  row: workflow state is not a user-authored field, and a conflict row
  for every lost claim race or late replay would be noise. The FR-19 hook
  journal skips losing workflow events: they do not report a state change
  or deliver to any hook adapter. This decision is persisted locally in
  the same transaction as apply, keyed by event ID, and survives restart.
  Events that won at ingest remain eligible even if a later event wins.
  Existing events ingested before this rule have no suppression marker;
  they are not retroactively reclassified.
- **Local mutations** need no check. Their Lamport clock is above
  every event the replica holds, so they are the winner when they are
  written.

Known residual in 0.5.x:

- Columns other than status, `closed_at` and `defer_until` (assignee,
  agent state, `previous_status`, progress) are written only by the
  events that write them locally. When events arrive out of order, an
  event that won when it arrived may leave such a column set, and the
  final winner may not overwrite it. Example: a claim applies, then a
  `done` with a higher key arrives; the assignee stays set. A replica
  that received the `done` first rejects the claim and keeps the
  assignee it had. Likewise, after a claim race in which the agent
  whose claim lost marks the node done before pulling, both replicas
  show `done`, each with its own agent as assignee. Status converges
  on every replica for claims and status changes that travel as events
  (see the item on local writes that emit no event), also when a
  malformed event is present (see the item on malformed workflow
  events). `closed_at` converges among replicas that received the
  events by sync, except as the item on the `closed_at` range
  describes; the originating store can differ (see the item on
  `closed_at` on the originating store).
- `defer_until` (the wake time of `mtix defer --until`) is cleared by
  every winning claim, unclaim and `transition_status`, including a
  transition into `deferred`, and only a `defer` event sets it. No 0.5.x
  client emits a `defer` event: a local defer emits `transition_status`,
  so the hub never carries the wake time. A `defer` event whose wake time
  falls outside UTC years 1 to 9999 stores none.
  A wake time therefore stays local to the store that set it in protocol
  1, by design (MTIX-112.17.16.11): a pulled `deferred` node has no
  `defer_until`, and a re-defer that only changes the wake time emits no
  event. Protocol 2 carries the wake time in a `defer` event. Worktree
  enrolment keeps `defer_until` out of its exclusion set, so a local wake
  time is reported as a difference rather than silently lost.
- `update_field` on `status`, `assignee` or `agent_state` keeps its
  per-field register above and is not compared with workflow events.
- `closed_at` on the originating store can differ from the replicas':
  - it stamps its own clock when the mutation runs, while replicas
    stamp the event's `wall_clock_ts`; the two are read separately, so
    they can differ within that second;
  - an invalidation leaves its `closed_at` as it was (NULL for an open
    node), while replicas stamp it (`invalidated` is terminal here);
  - a restore from `invalidated` keeps its `closed_at`, while replicas
    clear it.
- `closed_at` range: RFC 3339 has four-digit years and envelope
  validation rejects only a negative `wall_clock_ts`. When the
  winner's `wall_clock_ts` is outside years 1 to 9999, `closed_at`
  falls back to the apply time on that replica, so the node stays
  readable but its `closed_at` differs from the other replicas'.
- Local writes that emit no event (an auto-block when a dependency is
  added) are invisible to the winner check, so status can still differ
  there. Example: replica A claims a node while replica B adds a
  dependency that blocks it; B's auto-block emits no event, so after
  both pull A shows `blocked` and B `in_progress`.
- Cascades (MTIX-112.17.16.12): the applier never cascades, so a
  cascade cancel emits a `transition_status` to `cancelled` for the
  named node and for each descendant it cancels (in id order, each
  from the status the descendant held, with the cancel reason), then
  the `transition_status` of each dependent it unblocks (MTIX-95.21).
  A descendant that was already `done`, `cancelled` or `invalidated`
  gets none. A cascade delete emits a `delete` for the named node and
  for each live descendant it removes; a descendant that was already
  deleted keeps its earlier event. Applying one event per descendant
  recomputes progress above each (idempotent) and does not cascade
  again. A cascade made before this change emitted none for its
  descendants, so on other replicas those keep their previous status
  or stay live. An undelete still emits nothing.
- Unknown to-status: a `transition_status` to a status this build
  does not know (for example one added by a newer client) writes the
  status column (and `updated_at`) alone and logs a warning naming the
  event and the status. It does not fail the event: a failed event
  fails its whole pull batch, and the pull cursor never moves past it.
- Malformed workflow events: a `transition_status` whose payload
  cannot be decoded or has no to-status (missing, null or empty), and
  a `claim` or `defer` whose payload cannot be decoded (including an
  `until` that is not an RFC 3339 timestamp), are malformed. One Go
  rule decides this (`decodeWorkflowPayload` in
  `internal/store/sqlite/sync_workflow_payload.go`), and both the
  apply path and the winner check use it. A malformed event changes no
  node column, is recorded as applied, and never fails the event, so
  it does not stop the pull. It never counts as the held event, so it
  does not block an older workflow event, and the order in which a
  replica receives it does not change the status it ends on. When it
  beats every well-formed held event, apply logs a warning naming it.
  `unclaim` is never malformed: its payload is not read. In 0.5.x a
  malformed event is recorded as applied, not quarantined for retry,
  so a later build that could read it does not apply it either.
  Upgrade consequence: the winner check re-decodes stored payloads
  with the running build's rule. If a later build widens the rule, an
  event this build recorded as malformed (and never applied) would
  count as held there although its columns were never written, and it
  could block older events. Any widening of `decodeWorkflowPayload`
  must therefore ship with a step that re-applies or quarantines the
  events the old rule rejected.

## Hub-side conflict detection

`detectConflicts` in `internal/store/postgres/transport/push_pull.go`
runs INSIDE the push transaction:

```
for each incoming event e of op_type update_field / set_acceptance / set_prompt:
  prior_events = SELECT event_id, vector_clock FROM sync_events
                 WHERE node_id = e.node_id
                   AND op_type IN (update_field, set_acceptance, set_prompt)
                   AND event_id != e.event_id
  for each prior:
    if e.vector_clock.Concurrent(prior.vector_clock):
       INSERT INTO sync_conflicts (event_id_a, event_id_b, node_id, field_name, resolution='lww')
```

`VectorClock.Concurrent` is `!a.Dominates(b) && !b.Dominates(a) && !a.Equal(b)`.

The hub also INSERTs into `sync_events` itself in the same transaction
via `ON CONFLICT (event_id) DO NOTHING`, so a duplicate push writes
nothing. An event whose INSERT inserted no row is then checked against
the hub copy, with one query per batch (`event_id = ANY(...)`, served by
the primary key): when `node_id`, `op_type` and `payload` (compared as
JSON values) match, the event is acknowledged as already on the hub and
the pusher marks it pushed; otherwise it is reported as a mismatch and
never acknowledged, and the pusher holds it (source `push`, reason
`refused: the hub already holds this event id with a different ...`).
A lost commit acknowledgement, a crash before the local mark, or the
transport's retry after a commit error therefore cannot leave an event
pending forever (MTIX-95.3). Conflict detection runs only for an event
the push inserted, after its insert: an event already on the hub had
its conflicts recorded when it was inserted, and is not checked again. `mtix sync push` counts the events inserted
and the events already on the hub apart in its progress lines and
summary.

## Divergence detection

First-event-hash:

- `meta.sync.project_prefix` is the prefix of the local project.
- `meta.sync.first_event_hash` is the SHA-256 of the canonical
  marshaled representation of the lowest-lamport event ever emitted
  on this CLI.
- `sync_projects (project_prefix, first_event_hash)` on the hub
  records the canonical first-event-hash for each project.

`DetectDivergentHistory(localPrefix, localHash, hubPrefix, hubHash)`:

```
if localPrefix == "" or hubPrefix == "" or hubHash == "":
    return nil (no divergence — fresh hub or no local events)
if localPrefix != hubPrefix:
    return nil (different projects, not a divergence)
if localHash == hubHash:
    return nil (same first event — same lineage)
return ErrSyncDivergentHistory
```

`mtix sync init` runs this check before pushing. If a local project has
emitted events under prefix `PROJ` and the hub already has a different
first_event_hash for `PROJ`, init refuses and points the operator at
`mtix sync reconcile --import-as PARENT-ID` or `--rename-to`.

## Pull

`mtix sync pull` (and every pull the daemon runs) has two passes.

**Cursor pass.** The pull cursor is a keyset position, the tuple
`(lamport_clock, event_id)` of the last event pulled, kept in
`meta.sync.last_pulled_clock` and `meta.sync.last_pulled_event_id`
(MTIX-95.4). `PullEvents` returns the hub events after it, in that
order, in batches of `--limit` (default 1000):

```
WHERE (lamport_clock, event_id) > ($1, $2)
ORDER BY lamport_clock, event_id
LIMIT $3
```

Each next batch starts after the previous batch's last event. The event
id breaks Lamport ties: Lamport clocks are not unique, and before 0.5.4
the cursor was the batch's highest clock alone, so events that shared
it but did not fit in the batch were never pulled. Each batch is applied
in one local transaction, each event checked first and then applied
through `IdempotentApply` (see [Idempotent apply](#idempotent-apply)) in
its own savepoint; an event that fails is quarantined and the batch goes
on (see [Quarantine](#quarantine)). The cursor is saved in that same
transaction, at the batch's last event, quarantined events included,
except at a clock at or above 2^53 or beyond `sync.max_lamport_jump`,
decided from the clock itself. The batch's applies, its quarantine rows
and the cursor commit together or not at all, so a crash cannot leave
applied events behind an older cursor, or a cursor past events that
were neither applied nor quarantined.

**Upgrading from a Lamport-only cursor.** A store written by an earlier
version has only `meta.sync.last_pulled_clock`. When this version opens
the store it adds `meta.sync.last_pulled_event_id` and
`meta.sync.clone.checkpoint_event_id`, empty (`INSERT OR IGNORE`, no
schema version change). An empty event id sorts before every event id,
so the first pull reads the events at exactly the saved clock again:
`IdempotentApply` dedupes the ones already applied, and any that the
old paging skipped at that clock are applied. Events it skipped at
earlier clocks are recovered by the late-event sweep's one-time
comparison of the full hub history (below).

**Clone.** `mtix sync clone` pages the hub log by the same keyset. After
each batch it saves its `--resume` checkpoint, both halves, in
`meta.sync.clone.checkpoint` and `meta.sync.clone.checkpoint_event_id`
(a checkpoint without an event id resumes at its clock, idempotently).
When it completes it saves the pull cursor at the last event it cloned,
so the first pull after a clone asks the hub only for newer events.
Before 0.5.4 clone left the pull cursor at 0 and that first pull read
the whole hub log again. `mtix sync reconcile --discard-local` resets
both halves of the pull cursor.

**Hub index.** Hub migration 015 adds `idx_sync_events_lamport_event_id`
on `sync_events (lamport_clock, event_id)`, an additive
`CREATE INDEX IF NOT EXISTS`, so each page is read from the cursor on,
in index order.
`TestPullEvents_PlanUsesKeysetIndex_NoSeqScanNoSort` checks that the
planner can serve the query from it. Migrations run in `mtix sync init`
with the hub owner's DSN, so an existing hub gets the index the next
time its owner runs `mtix sync init`. Every migration runs in one
transaction (see [Migration single-flight](#migration-single-flight)),
so the index is built inside it, not concurrently. Its SHARE lock blocks
writers until commit, but allows event SELECTs when no missing column or
other exclusive DDL needs adding. See the locking and deadline details below.
Until the index exists, pulls return the same events, but
each page scans and sorts `sync_events`.

The Lamport clock is stamped by the client that wrote the event, not by
the hub. A teammate who worked offline pushes events stamped below the
cursors of teammates who kept working, so the cursor pass never returns
them.

**Straddling pushes.** A late push can straddle the cursor: a node's
create stamped below it and an edit of that node above it (one offline
client made more events than the cursor gap, or a teammate who received
the node edited it). The cursor pass then returns the edit without its
create, and the edit's apply fails because the node is missing
(`model.ErrNotFound`). The edit is quarantined and the cursor moves past
it. The late-event sweep below delivers the create in Lamport order, and
the quarantine retry at the end of the same pull applies the edit
(stderr says `quarantined event <id>`, then `N quarantined events
applied on retry`). Before quarantine (MTIX-95.11) the failed batch
rolled back and pull retried the cursor pass once after the sweep.
Together with the sweep's Lamport order, this is how a node's create
always applies before its edits.

**Late-event sweep** (`cmd/mtix/sync_pull_sweep.go`,
`cmd/mtix/sync_pull_sweep_apply.go`, `transport/late_events.go`). After
the cursor pass, pull runs two phases.

1. **Listing.** It lists hub event ids in `(created_at, event_id)` keyset
   pages of `--limit`. Normally that is the ids created since
   `meta.sync.last_sweep_at` minus a 15-minute overlap. When
   `meta.sync.last_sweep_at` is empty (the first pull after upgrading,
   after `mtix sync clone`, or after `mtix sync reconcile
   --discard-local`), it lists the full id history instead, once, from
   the zero position. It diffs each page against the ids this store holds
   in `sync_events` (its own events and every mirrored one) or
   `applied_events`, or has quarantined (`sync_quarantine`; the
   quarantine retries those itself), and stages the missing ids, each
   with its Lamport
   clock (the listing returns it), in the local table
   `sync_sweep_pending`. It applies nothing: the listing order is not
   causal. One client's push gives all its events the same `created_at`,
   so their order is event-id order, and an edit can carry a smaller
   event id than its node's create (after a clock step-back on that
   client); a create that had to be renumbered is pushed after edits it
   precedes.
2. **Apply**, once the listing is complete. It reads the staged ids in
   pull order (Lamport clock, then event id), `--limit` at a time; for
   each chunk it fetches the events by id and applies them through the
   same checks and `IdempotentApply` path in one transaction, removing
   each id from `sync_sweep_pending` in that transaction. An event that
   fails is quarantined with source `sweep` and removed from
   `sync_sweep_pending` in the same transaction. Every chunk's clocks are at
   or above the previous chunk's, so the order is global while memory and
   each transaction stay bounded by `--limit`, and a pull stopped between
   chunks resumes at the next one. Lamport order is causal: an event is always
   stamped above every event its client had applied when it was made, so
   a node's create applies before any edit of that node. Recovered events
   are late and low-Lamport by construction, so a recovered `claim`,
   `unclaim`, `defer` or `transition_status` goes through the workflow
   winner rule (see
   [Workflow events](#workflow-events-last-writer-wins-at-ingest)): one
   older than the node's newest held workflow event is recorded as
   received and changes nothing. A staged id this store now holds, or
   that the hub no longer has, is removed without an apply.
3. **Finish.** When nothing is left staged, it records the hub time read
   before its first page in `meta.sync.last_sweep_at` (RFC 3339, UTC)
   and clears the listing progress. If a concurrent pull has staged ids
   meanwhile, it records nothing and reports no error; a later pull
   applies those ids and records the sweep.

**Resumable.** On a large hub the one-time full diff can take longer
than one pull may run (a daemon pull has a 60-second deadline), and so
can a window after a long absence. With each page's staged ids, in the
same local transaction, the listing saves its position in
`meta.sync.sweep_after_id` and `meta.sync.sweep_after_created_at` (the
last listed id) and the hub time read before its first page in
`meta.sync.sweep_started_at` (RFC 3339 UTC). A last page with nothing
to stage writes nothing. A pull that stops in either phase keeps its
progress, its staged ids and the old `meta.sync.last_sweep_at`. The
next pull resumes listing after the saved position with the saved start
time (stderr says `late-event sweep: resuming the full hub event
comparison after <id>`, or `late-event sweep: resuming after <id>` for
a window), then applies every staged id, including those an earlier
pull left, still in Lamport order because the lower clocks were applied
first. Events created while a sweep was interrupted are covered by the
next window, which starts 15 minutes before that start time. A saved
time that is not an RFC 3339 time is reported and the listing restarts
from its own start. `mtix sync reconcile --discard-local` and `mtix sync
clone` clear the progress keys, the staged ids and
`meta.sync.last_sweep_at`.

The sweep does not move the pull cursor. After a full-history diff
pull prints `late-event sweep (first run, full hub history): N late
events recovered`, even when N is 0; after a windowed sweep it prints
`late-event sweep: N late events recovered` only when N > 0; N counts
the events this pull recovered. `mtix sync status` shows `last sweep`
(`last_sweep_at` in `--json`; empty or `never` before the first sweep
completes). While the full diff is part-way done (saved listing
progress or staged ids), the table shows `never (full hub comparison in
progress)` and `--json` sets `full_sweep_in_progress` to true;
`sweep_pending_events` in `--json` counts the staged ids. A value that is not an RFC 3339 time
is reported on stderr and replaced by a full-history diff. A
full-history diff also reports on stderr how many hub ids this pull
compared in how many pages (`late-event sweep: compared N hub event ids
in P pages`).

**Hub clock only.** `created_at` is `DEFAULT now()` on the hub, the
start time of the push transaction. Each listing statement also returns
the hub's `now()`, and the window and `meta.sync.last_sweep_at` are
computed from that value alone, never from this machine's clock, so a
skewed client clock changes nothing. Because `created_at` is the
transaction's start time, a push that started before a sweep can
commit after it with an earlier `created_at`. The 15-minute overlap
covers push transactions of normal length, which take seconds. Each push
attempt sets two bounds with parameterized `set_config(..., true)` before
its first hub read: `idle_in_transaction_session_timeout` to one minute
and, where `pg_settings` exposes it (Postgres 17+), `transaction_timeout`
to ten minutes. Both are transaction-local and provider-independent;
commit or rollback restores the session settings. A suspended client
therefore loses its idle transaction and all its uncommitted events after
one minute. The ten-minute transaction bound also stops a push that stays
active, and is sized by reasoning, not measurement, for a full 100-event batch
(a few hub round trips per event, plus registry lock waits of up to 10
seconds each) over a slow link, while staying under the 15-minute overlap. The hub reports either
abort as SQLSTATE 25P03 or 25P04; the client treats both as retryable and
retries the push automatically, idempotently; if the retries are
exhausted the events stay pending and the next sync pushes them again. Older servers bound idle periods only: repeated shorter
pauses and statements can still exceed the overlap in total, since the
10-second `statement_timeout` limits each statement. A hub-assigned event
order in a later protocol version remains the complete fix.

**Cost.** In the common case, where nothing is missing and the window
holds at most `--limit` ids, the sweep adds one hub query to each pull:
the id listing, which also returns the hub clock. A larger window adds
one listing query per further `--limit` ids, and late events add one
fetch per `--limit` of them. The quarantine retry reads and writes only
the local store and adds no hub query. The first sweep on a store pages through
the full id history once, across as many pulls as it needs. The sweep
runs only inside a pull and has no timer, so an idle hub that scales to
zero stays idle; a daemon that pulls on an interval runs the sweep on
each of its pulls. Hub migration 014 adds `idx_sync_events_created_at`
(an additive `CREATE INDEX IF NOT EXISTS`) so each listing page reads
only its own rows. Migrations run in `mtix sync init` and need the hub
owner, so an existing hub gets the index the next time its owner runs
`mtix sync init`. Until then each listing page scans `sync_events`
once: one scan per pull for a window, and one per page for the full
diff, which the saved progress spreads across pulls. The fetch by id
always uses the primary key.
`TestLateEventQueries_PlanUsesIndex_ServesSweepWithoutSeqScan` checks
that the planner can serve each query from its index.

**Failure.** A recovered event that fails its checks or its apply is
quarantined like one from the cursor pass, and the sweep completes and
records its time. A hub failure (a listing or fetch that fails, a hub
that returns no clock) fails the pull; the events it has not applied
stay staged, and the next pull applies them after the events with
lower Lamport clocks.

## Quarantine

`cmd/mtix/sync_pull_quarantine.go`,
`internal/sync/validator/validator_ingest.go`,
`internal/store/sqlite/sync_quarantine.go` and
`internal/store/sqlite/schema_quarantine.go` (MTIX-95.11). The hub checks
an event when it is pushed, but a replica cannot trust that every hub
row passed that check (a row written by an older or modified client, or
directly into the database). Pull therefore checks every event it
receives, from the cursor pass or the late-event sweep, before applying
it, in this order:

1. **Lamport clock** (`validator.CheckIngestClock`). A clock at or above
   2^53 is refused (FR-18.7 overflow guard), and so is a clock more than
   `sync.max_lamport_jump` above the local clock (`meta.sync.lamport`,
   read in the batch's transaction). The clock is checked first, so an
   event with an extreme clock is always refused for its clock, whatever
   else is wrong with it. The default bound is 2^32 (4294967296). A
   Lamport gap is bounded by the number of events a replica has not yet
   seen, so no real history comes near it, while no single event can
   carry the clock near 2^53, after which every event this replica emits
   would be refused at push. Set it with `mtix config set
   sync.max_lamport_jump <positive integer>`; any other value is refused,
   and one edited into `config.yaml` by hand is ignored in favour of the
   default. A failure to read the local clock is a local fault: it fails
   the batch and never quarantines a hub event.
2. **Envelope.** The FR-18.7 validation the hub runs at push
   (`validator.ValidateIngest`, which shares its rules with `Validate`):
   payload at most 64 KB and nesting depth at most 10, vector clock at
   most 100 entries, each below 2^53, and the id grammars (`author_id`,
   `author_machine_hash`, `project_prefix`, `op_type`). A hub row the
   transport could not fully decode (a `vector_clock` that is not a map
   of counters) is returned marked malformed instead of failing the whole
   pull, and is refused here. The clock-relative FR-18.8 rule only warns:
   an event stamped more than 24 hours ahead of this machine's clock is
   applied, with `WARN: pull: event <id> is stamped more than 24h ahead
   of this machine's clock` on stderr (review F-25). The hub refuses such
   an event at push, but at ingest this machine's clock may be the wrong
   one, and refusing a hub event would make this replica diverge from its
   peers.
3. **Task ids** (`validator.ValidateEventNodeIDs`, MTIX-187). The
   event's `node_id`, a `create_node` payload's `parent_id` (when set)
   and a `link_dep` or `unlink_dep` payload's `depends_on_node_id`
   (always) must match the node id grammar (`model.ValidateSyncNodeID`):
   `PREFIX-<root>` followed by `.<segment>` parts, a numeric root,
   numeric or uid child segments, ASCII only and no empty segment. The
   prefix follows the sync `project_prefix` grammar, which admits `_`
   (MTIX-95.17). mtix never creates any other id, so an event that names
   one came from another client or a hub row changed by hand. It is
   refused with `validator.ErrInvalidNodeID` (the reason contains
   `invalid node id`, the field and the id), and no retry applies it.
   Push does not run this check, so a replica that already holds such a
   task can still push its changes; the relay ingest runs it after its
   envelope check, and `Store.Import` refuses a file that names such an
   id unless the store already holds a task with that id. `mtix sync
   status` counts these quarantined events (`quarantined_invalid_ids`)
   and the local tasks with such an id (`invalid_node_ids`), and `mtix
   sync doctor` warns in its `valid node ids` check, naming each local
   task and its uid.

An admitted event is applied through `IdempotentApply` inside its own
savepoint. An event that fails a check or its apply has the savepoint
rolled back (its mirror row in `sync_events` included) and is stored in
the local table `sync_quarantine` instead:

| Column | Meaning |
|---|---|
| `event_id` | primary key |
| `source` | the pass that first quarantined it: `pull` (cursor pass) or `sweep` |
| `raw_event` | the event as JSON, as pulled |
| `reason` | why it was first quarantined (one line, control characters removed) |
| `first_seen`, `last_attempt` | RFC 3339 UTC |
| `attempts` | every failed attempt, the first included |
| `cli_version` | the mtix version that first quarantined it |

The batch goes on with the next event. A quarantined event is never
written to `sync_events` and never advances the local Lamport or vector
clock. A later failure of the same event counts one attempt and moves
`last_attempt`; nothing else in its row is rewritten. When the cursor
pass or the sweep meets an event that is already quarantined, it leaves
the event to the quarantine retry without touching its row. An event
already in `applied_events` skips the checks: `IdempotentApply` dedupes
it with no clock change. The hub copy of this replica's own event, which
is only in `sync_events` until a pull acknowledges it, is checked like
any other, since its hub row can be changed after the push; a legitimate
copy always passes.

**Cursor.** The pull cursor moves past quarantined events, except past
a Lamport clock at or above 2^53 or more than `sync.max_lamport_jump`
above the local clock after the batch. That decision comes from the
clock itself, never from the reason recorded for the event: a cursor at
an extreme clock would stop the cursor pass from returning any later
event. Only a failure of the transaction itself fails the batch:
reading the local clock, a savepoint or quarantine write, or a pull
that is cancelled or times out, which never quarantines the event it
was on.

**Retry.** Every pull retries the whole quarantine, in Lamport order
(the `lamport_clock` of `raw_event`, then `event_id`), `--limit` rows
per local transaction: at the start of the pull, before the hub is
contacted (so it also runs when the hub is unreachable), and again at
the end of a pull that applied events, since those can be what a
quarantined event lacked (a `link_dep` target, a node's create). A row
whose event is already in `applied_events` (for example after `mtix sync
clone` applied it) is removed before any check. Every other row goes
through the same checks and its own savepoint, including a row for this
replica's own event that is only in `sync_events`: an event that applies is removed; one that fails again
stays, with `attempts` and `last_attempt` updated. The retry uses the
stored raw event and contacts no hub. `mtix sync reconcile
--discard-local` empties the quarantine with the rest of the local
sync state, and deletes local tasks and unpushed changes (its dry run
shows only the node count); the next pull runs the checks again and
quarantines again what still fails. The agent guidance requires `mtix
sync push` and a pending count of 0 before it; the command then asks for the ticket count, typed at an interactive terminal, so it cannot run unattended. A
quarantined copy of this replica's own event (its hub row changed after
the push) never clears by itself, because every retry re-checks the
stored copy, even after the hub row is repaired; the documented order is:
repair the hub row, push, then discard-local and pull. Discarding first
would drop the replica's own true copy, which would then return only as
a quarantined hub event.

**Clone.** `mtix sync clone` has no quarantine for failing checks and stays all or
nothing, so it runs the same checks (`checkPulledEvent`: the clock, then
the envelope, a malformed row included) on every hub event before it
writes anything (`preflightClone`, `cmd/mtix/sync_clone_check.go`), with
the running clock the clone would have (the local clock, then the
highest clock checked so far). When any event fails, clone refuses the
whole clone and writes nothing; the refusal names the event and the
reason and gives the recovery (`cloneRecovery`): on the fresh store,
`mtix sync pull`, which quarantines the event and applies the rest;
`mtix sync reconcile --discard-local` only on a store that already
holds sync state, after a push and a pending count of 0, since it deletes
local tasks and unpushed changes; it then asks for the ticket count, typed at
an interactive terminal, so it cannot run unattended. The apply
checks each event again, so an event pushed to the hub after the check
stops the clone at that batch. A clone that completes resets the
quarantine along with the late-event sweep state, since every hub event
passed. The check reads the hub's event log once more before the apply
reads it.

**Cost per pull.** The retry reads every quarantined row and writes
`attempts` and `last_attempt` for each one that fails again, up to twice
per pull (start and end), in the local database only. An event refused
for its clock keeps the cursor below it, so every cursor pass downloads
it from the hub again (one row each; the cursor pass leaves it to the
retry and writes nothing for it). None of this adds a hub query or wakes
an idle hub; a daemon that pulls on an interval repeats it on each pull.

**Surfaces.** Pull prints each newly quarantined event on stderr and, at
the end, `quarantine: N pulled events held, not applied` on stdout. `mtix
sync status` shows `quarantined events` (`quarantined_events` in
`--json`). `mtix sync quarantine list` (`--json` for an array) lists
every quarantined event read-only through the service layer: event id,
node, op, attempts, first seen, last attempt and reason, and in JSON
also the Lamport clock, source and CLI version. `mtix sync doctor` has a
`quarantined events` check that fails while any pulled event is unacknowledged; its
detail says the events are retried on every pull, to run `mtix sync
pull` first, and to list them with `mtix sync quarantine list`.

The table is created with `CREATE TABLE IF NOT EXISTS` the next time
mtix opens the store (no schema version change) and is local only.

**Audited invalid-node-id recovery.** After inspection and reporting to the hub
maintainer, `mtix sync quarantine acknowledge --handle <handle> --reason <text>` (the handle is the first 12 hex characters of the SHA-256 of the exact event id bytes, printed by `mtix sync quarantine list`, so ids with NUL or invalid UTF-8 can be named; `<event-id>` also works for an ordinary id) records
an immutable local receipt accepting one pulled invalid-node-id event as
unapplied. Eligibility is based on the retained raw event and the node-id
validator, not the stored reason: only `pull`/`sweep` sources are eligible.
Push holds, unrelated failures, malformed raw JSON, event-id mismatches and
missing or blank reasons are refused. No terminal or hub connection is needed.
The first receipt records the resolved process author, reason, UTC
time and SHA256 of the exact retained raw bytes; a valid repeat returns that
receipt unchanged. Reasons are limited to 500 UTF-8 bytes. Repeats explicitly report
that the first receipt stands and the supplied reason was not recorded; response
JSON includes `already_acknowledged` (`true` for repeats, `false` for new receipts).
A different raw event with the same id needs a fresh receipt.

Doctor's Fix names the event by its handle: the first 12 hex characters of the SHA-256 of the exact event id bytes, which `mtix sync quarantine list` also prints in a HANDLE column (`handle` and `event_id_sha256` in `--json`). The handle is always printable and typeable, even when the id holds NUL, invalid UTF-8 or shell metacharacters, so the printed command can be copied as it is: `mtix sync quarantine acknowledge --handle <handle> --reason '<your explanation>'`. Replace `<your explanation>` with why this event is safe to accept as unapplied; without `--reason` the command is refused. A handle may be shortened to 8 hex characters; one that matches more than one event is refused with the length that separates them. Use the positional `<event-id>` form only for an ordinary id. Then run doctor again after each acknowledgement. Use `mtix sync quarantine list --json` to report the original id to the operator; JSON keeps NUL and escapable bytes in the id exactly but shows invalid UTF-8 bytes as U+FFFD; `event_id_sha256` and the handle always name the exact stored bytes. A printed handle may be longer than 12 characters when two retained events share a shorter prefix.

The additive `sync_quarantine_acknowledgements` table is local only, outside
exports/imports and the sync protocol, with no schema version bump. Receipts
survive later quarantine removal. The guarded transaction rechecks source and
raw bytes before persisting; any write/read error fails closed. A legacy store
opened read-only without the additive table treats every pulled event as
unacknowledged and refuses acknowledgement writes.

Acknowledgement never applies or removes the retained event, changes its original
reason, clocks, cursors, nodes, sync/applied logs or hub, or acknowledges another
replica. Every pull still retries it. Status retains the unapplied total and
adds `acknowledged_quarantined_events` and `unacknowledged_quarantined_events`.
List text marks acknowledged rows, and JSON adds optional `acknowledgement`
metadata (`actor`, `reason`, `acknowledged_at`, `raw_event_sha256`). Doctor passes
its quarantine check only at zero unacknowledged pulled rows and reports the
retained acknowledged count; other failures retain their results. Verify those
counts and receipts, rather than expecting the retained total to become zero.

The same table holds the events push holds back, with source `push`
(see [Push: held events](#push-held-events)). The pull side leaves those
rows alone: the quarantine retry skips them, `CountQuarantined` (status,
doctor, pull's summary) counts only pulled rows, `RemoveQuarantined`
never deletes a push row, and the clone reset (`ClearQuarantine`) keeps
them. `mtix sync reconcile --discard-local` empties the whole table,
push rows included, together with `sync_events`.

## Idempotent apply

A replica applies each event at most once. `event_id` is the dedupe
key, checked against two local tables. On apply:

```
if event_id already in applied_events:
    return nil (already applied, no-op)
if event_id already in local sync_events (any sync_status):
    # own-event rule: this replica already holds the event
    advance lamport, merge VC (both from the LOCAL row's clocks),
    INSERT OR IGNORE into applied_events
    return nil (no dispatch, no conflict row, no new sync_events row)
mirror into sync_events (sync_status = 'applied')
if op_type is a workflow op and the event loses its node's workflow
    state (see "Workflow events" above):
    skip the dispatch (no node column, no conflict row)
else dispatch to applyCreateNode / applyUpdateField / ... per op_type
    (with LWW resolution and conflict logging for field ops)
advance lamport, merge VC, INSERT into applied_events
```

**Own-event rule.** A pull returns every hub event past the cursor,
including the events this CLI pushed itself. A locally emitted event
never passes through apply when it is emitted, so it is not in
`applied_events` when it first comes back; it is already in the local
`sync_events` log (`pending`, `pushed` or `conflicted`). Apply therefore
treats any event whose `event_id` is already in `sync_events` as held:
it merges the clocks of the local `sync_events` row, never those of the
pulled copy, and records the event in `applied_events` with the local
row's Lamport clock, but never applies it again. The local row is what
this replica emitted; the hub row of a pushed event can be changed on
the hub (MTIX-95.11). Pull's ingest checks also run on the hub copy of
an own event until it is acknowledged: only an event already in
`applied_events` skips them (see [Quarantine](#quarantine)). Applying it again would log a spurious LWW
conflict for every field update whose field has any other event in the
local log, earlier or newer (the same pair twice when the field was
written twice), and a replayed
`claim`, `unclaim`, `defer` or `transition_status`, which applied
unconditionally before workflow events were resolved by
last-writer-wins, would overwrite newer local state: claim, push, done,
pull would leave the node `in_progress` with `closed_at` still set.
The workflow rule above now rejects such a replay on its own as well,
so a replayed own workflow event that the own-event rule misses (for
example after the local store was restored from a backup) still
cannot revert newer local state.

Events from other CLIs are not in the local log until apply mirrors
them, so they keep the LWW resolution and conflict logging described in
[LWW resolution](#lww-resolution-apply-time), unchanged.

Replay of any event is a no-op. The same event may flow through
multiple CLIs (push → hub → pull on another CLI → re-pull on the
originator). A re-pull of a foreign event stops at its `applied_events`
row. The originator's own event stops at its `sync_events` row the
first time it returns, and at its `applied_events` row after that.
Earlier revisions of this document said the originator's
`applied_events` row alone blocked the re-apply; it did not, because
an emitted event has no such row until a pull records one.

Hooks are unaffected. The own-event rule adds no `sync_events` row, so
hook dispatch and inbox delivery still see each event exactly once. The
hook journal's `Synced` flag keeps its semantics: it is still derived
from `applied_events`, and an own event returned by a pull is recorded
there, as it was before this rule.

## Merge import and the sync log

A merge import (`mtix import --mode merge`) writes no sync events, so on a store that syncs it is refused
before any write (`sqlite.ErrMergeOnSyncedStore`, the same evidence as the replace guard below); a later hub
edit would otherwise overwrite the merged values by last-writer-wins. The automatic import is a replace; on a
store that syncs it is refused when the file changes a task the store holds or adds a dependency with an end the
store holds (refusal kind `merge_synced`; `mtix sync --fix` ends it, and a pull alone does not) and imports a file
that only adds tasks and links between them, which stay local only unless their author pushed them (the import writes no sync event). `mtix sync --fix` keeps a copy of the `.mtix/tasks.json` on disk, when it differs from the last export, at
`.mtix/data/refused-boards/tasks-<UTC time>.json` first. Journaling merges is future work.

## Replace import and the sync log

A replace import (`mtix import --mode replace`, and the automatic import
of a changed `.mtix/tasks.json`) deletes the local nodes and writes the
file's. It writes no sync event and deletes none, so on a replica that
syncs it can leave events in the local log whose effect is no longer on
the board: a node the file lacks is gone while its `create_node` event
stays. A later pull cannot repair that. The cursor is already past those
events, and the own-event rule acknowledges any event the log holds
instead of applying it, so the board stays behind the hub for good
(projection drift, ADR-006 section 5.3; MTIX-107.31).

**Decision: refuse.** Of the three ways to keep the board and the log
consistent (refuse the replace on a replica that syncs; clear
`sync_events` and `applied_events` and reset the pull cursor in the
replace's transaction, so the next pull rebuilds from the hub; or
re-derive the missing nodes from the held events), mtix refuses. Clearing
the log would also discard unpushed local events and rewind the inbox,
hook and relay cursors keyed to it, which is what `mtix sync reconcile
--discard-local` does on purpose, behind its own confirmation.
Re-deriving nodes from events would make an import write sync state.
Refusing changes nothing and names the way out.

- **`mtix import --mode replace`** is refused, before the typed
  confirmation and with nothing written, when the store holds nodes and
  syncs with a hub or relay: it carries the hub-connected mark, holds an
  event it pulled (`applied_events`) or pushed (a `sync_events` row past
  `pending`), a DSN is configured, or local config shows a hub or relay.
  The error wraps `sqlite.ErrReplaceOnSyncedStore` and names the
  recovery: `mtix sync push`, check that `mtix sync status` shows
  `pending` 0, then `mtix sync reconcile --discard-local --yes`, then
  `mtix sync pull`. A replace into an empty store, such as
  a restore into a fresh data directory, deletes nothing and runs as
  before. A store counts as synced when it carries the hub-connected
  mark, holds a pulled event or an event past `pending`, or has
  published to or ingested from a file relay (a relay publish keeps the
  journal events pending, so the relay cursors are read too). The
  relay publisher writes its cursor only after the append, so a first
  publish that crashed or failed to advance leaves no cursor: the
  automatic import therefore records the local hub or relay evidence (a
  configured relay directory, hub endpoint or stored DSN) as the
  hub-connected mark before it imports, and fails closed, importing
  nothing, if that evidence cannot be read or stored (MTIX-107.31.7).
  One helper gathers the evidence for the automatic import, the
  command-line replace guard and the doctor check (MTIX-107.31.8): the
  config keys (`sync.relay.dir`, `sync.enabled`, `sync.endpoint`), a DSN
  in the secrets file, one that `transport.Source` refuses, and an
  exported `MTIX_SYNC_DSN`. The exported DSN is transient: it makes the
  automatic import treat the store as synced for that import
  (`sqlite.AsSyncedStore`), so a replace that would delete local data or
  drop a task the sync log holds is refused, and `mtix import --mode
  replace` is refused while it is set; it is never recorded as the mark.
  The command-line guard already counted a refused DSN (a DSN key in a
  tracked config file, or a secrets file with the wrong mode, even an
  empty one); the automatic import now counts it too, transiently, and
  does not record it. Only a DSN in the secrets file, whatever its mode,
  is recorded as the mark, by its content. Unreadable evidence (a
  secrets file that is not a regular file or cannot be opened, a config
  key that cannot be read) is an error: the automatic import stops, and
  the command-line guards refuse, naming the cause. A missing secrets
  file is no evidence.
- **On a store that never synced** nothing was shared, so every event
  is still pending, and a replace that drops a task discards, in the
  same transaction, the pending events of that task (matched by uid, as
  the synced-store guard matches), their held copies in
  `sync_quarantine`, and the pending link events whose target is the
  dropped task. Without that, the first push after a hub or relay is
  configured would create a task the board does not hold. A retained or
  renumbered task keeps its events (MTIX-107.31.3).
- **Every replace** (the store's `Import` in replace mode, which the
  automatic import also uses) is refused in its own transaction, before
  anything is deleted, when the store has synced and the file does not
  hold, as the same task, a local node that has an event in
  `sync_events`. A task is the same task by its uid, as the comparison of
  the automatic import (`DiffReplace`) takes it: a file that keeps a
  task's number but drops or changes its uid loses the task, because the
  logged creation is left without a task and a later pull fails with
  `not found`. A task that keeps its number and title and takes the
  file's uid is not refused while its creation is still pending: its
  pending events are carried to the new uid (MTIX-95.31.16). The same holds for a task
  whose uid is a marked backfill uid, which a board written before uids
  were shared replaces with the file's. A board that only renumbers
  a task keeps its uid and imports, as before, and so does a teammate's
  board that adds tasks.

**Doctor.** `mtix sync doctor` (and `mtix doctor`) runs the `board
matches sync log` check on a replica that syncs. It fails while the log
holds a `create_node` event whose task is not on the board by uid (by
number only for an event that carries no uid) and has no `delete` event
(`mtix gc` purges deleted nodes, which is not drift), names the nodes, and
prints the steps to run one at a time: `mtix sync push`, check that `mtix
sync status` shows `pending` 0, then `mtix sync reconcile --discard-local
--yes`, then `mtix sync pull`. A renumbered task is not drift; a task
whose uid was replaced under its number is.

## Migration single-flight

Schema migration on the hub is gated by
`pg_advisory_xact_lock(AdvisoryLockKey)` where `AdvisoryLockKey` is the
hash of the constant string `"mtix_sync_migration"` (FR-18.14). All CLIs
hash the same string to the same lock key.

10 concurrent CLIs all calling `Migrate()` will serialize on this lock;
only one runs the DDL, the others see the schema is current and return
cleanly. See `internal/store/postgres/transport/migrate.go` and
`TestMigrate_ConcurrentSingleFlight`.

**Init locking and deadlines.** `mtix sync init` allows 30 seconds to connect,
then a separate `--migrate-timeout` (default `5m`, positive Go duration)
for the entire migration, including waiting for the migration advisory lock.
Other init callers and admin commands (`mtix sync migrate`,
`mtix sync repair-uids` and `mtix sync harden --apply`) take this lock too;
their own deadlines may end the wait first. Ordinary pushes and pulls do
not acquire it. Migrations still replay to restore missing functions and triggers.
Migrations 010 and 013 check the column catalog before ALTER: an up-to-date
`sync_events` takes no `ACCESS EXCLUSIVE` column lock, so event SELECTs can
continue. Adding a missing column blocks both event reads and writes until
commit or rollback. The migration's index statements (including first builds
of 014/015) take `SHARE` locks that block event writes until the transaction
ends, even when every index already exists. Index statements alone allow
event SELECTs. Migration 006 skips unchanged, enabled
audit/conflict triggers, so an up-to-date hub takes no `ACCESS EXCLUSIVE`
relation lock. Trigger repair drops and recreates a trigger, blocking reads
and writes on its table until commit or rollback. Thus init can still delay
a push, even on a current hub. A queued exclusive lock can also make later
SELECTs wait. Schedule upgrades and restore initialization when a sync pause
is acceptable.

On migration deadline expiry, init names `--migrate-timeout`. Migration is
atomic: an interrupted index build rolls back. Retry as the hub owner using
the larger budget printed in the error. For a default-budget timeout,
`mtix sync init --migrate-timeout=15m` is one example; increase it further for
the hub's size, then run `mtix sync doctor`. This also applies to a joiner's first init and
the post-restore runbook: repeated short retries cannot finish an index that
always exceeds the budget. Locks last until commit or rollback, within the
migration budget plus server cancellation/rollback cleanup; an earlier caller
cancellation or server timeout can end the attempt sooner. Waiting pushes and
pulls have their own statement timeout and retry limits (normally five
10-second attempts plus backoff), and may fail before init ends. Their queued
events and pull cursor survive; retry them after init succeeds. After migration,
registry checks and hub registration get a fresh 30-second budget.

## Transport security

- TLS posture is enforced by `ApproveDSN` (`transport/posture.go`),
  which `EnforceTLSPosture` (`transport/dsn.go`) wraps. It parses the
  DSN once, and the pool opens from the configuration it approves.
  Default sslmode is `verify-full`; weaker modes refused unless
  `--insecure-tls` is set AND every host the connection may use is
  loopback or a local Unix-domain socket.
- `MTIX_SYNC_SSLROOTCERT` populates `sslrootcert` for managed-PG
  providers that require a CA bundle.
- DSN sourcing (`Source()`) order: `MTIX_SYNC_DSN` env → `.mtix/secrets`
  (mode 0600 enforced). `Source()` refuses to load if any tracked config
  file under `.mtix/` mentions a DSN-shaped key — fail-closed at the
  earliest detectable misconfiguration. Positional DSN arguments are no
  longer accepted; set `MTIX_SYNC_DSN` or `.mtix/secrets`.
- Every error path passes through `redact.DSN`. `cmd/mtix/main.go`
  wraps with `defer redact.Recover` so panics with a DSN in scope are
  scrubbed before the runtime printer.
- Connection pool: `MaxConns = 5` per FR-18 / MTIX-15.10 (10 active
  developers × 5 conns ≤ 50, well within managed-PG defaults).

## Queue management

- `sync.max_queue_size` in `meta` caps the pending queue per CLI.
  Default `0` (unlimited). On overflow, `enforceQueueLimit` returns
  `model.ErrSyncQueueFull` from the emit path; the new event is
  rejected, NOT silently dropped.
- `pushBatchSize` defaults to 100 events per batch in
  `cmd/mtix/sync_push.go`. `pullBatchSize` defaults to 1000 in
  `cmd/mtix/sync_pull.go` (pull is read-only on the hub so larger
  batches are safe).

## Push: held events

`cmd/mtix/sync_push.go` (`pushLoop`, `readPendingBatch`),
`cmd/mtix/sync_push_hold.go`, `internal/store/postgres/transport/push_validate.go`
and `internal/store/sqlite/sync_push_hold.go` (MTIX-95.12, review F-15).
`PushEvents` refuses a whole batch that holds an invalid event (FR-18.7),
and the local field limits allow more than the 64 KB payload cap (a new
task's prompt may be 100 KB; acceptance, comments and later edits of a
description or prompt are not size-limited locally). Before 0.5.4 one such
event failed its batch on every push, and because it stayed at the head
of the queue the client stopped pushing altogether.

1. **Settle first.** Every push starts with `releasePushHolds`
   (`cmd/mtix/sync_push_hold_release.go`), which settles the push rows
   before any event is read. It reads every push hold in one query
   (`sqlite.HeldPushEvents`, which also resolves the task each held event
   is about: the node whose uid is the event's uid, through
   `idx_nodes_uid`). A temporary clock hold is validated again at the
   store's clock, and one that passes is released. Every dependent hold is
   then re-evaluated with the subtree rule below, in queue order (Lamport
   order, where a task's creation precedes every event of its subtree made
   on this replica): kept with its nearest held creation's reason
   (relabeled when that changed) while one is left above it (for a link,
   while one is left before it); otherwise validated with
   `transport.ValidatePushEvent` and released if it passes. A dependent that fails stays held under its own reason, its row
   (first_seen, attempts) kept, and a creation among those keeps blocking
   its own subtree; the pass is then run again with those kept, which
   releases nothing new. So a creation whose clock hold cleared is
   released together with every valid event of its subtree, and the push
   that released them sends them as ordinary pending events. A released
   creation is removed only from the keys it was filed under (a reverse
   index), so releasing many is linear. Every clock hold and dependent
   that stays has an attempt counted. Releases are one statement
   (`ReleasePushHolds`), the attempts one statement per kind over the
   holds left (`NotePushHoldAttempts`), and relabels one update per
   relabeled hold (`SetPushHoldReasons`).
2. **The subtree rule** (`cmd/mtix/sync_push_hold_rule.go`). In 0.5.x an
   event names its task by display number (`node_id`) only, so a teammate
   who created a task with the same number would apply another replica's
   events for that number to their own task (review r1 S0). While a
   task's creation is held, none of the changes of its subtree are sent:
   push holds an event, before any other check, when the task it is about
   is the held creation's task or lies below it in the local tree now,
   including a creation held earlier in the same batch and an event made
   after the last push. The task an event is about is the node whose uid
   is the event's `uid` (`sqlite.PushSubjects` for a batch, read only when
   a creation is held or the batch has a refused one), soft-deleted or
   not; its current number and the held creation's current number are
   compared by dot-path prefix. A renumber (an import merge or a settle on
   this machine, or one the hub asks for during a push) moves a whole
   subtree and keeps uids, so an event made under an earlier number is
   still found, and a task that later takes an old number is not held
   (review r5 S1, S2). A held creation's task can carry a uid its event
   does not (run 2, review r1 S1, S2): a merge import can give it the
   file's uid (MTIX-95.31.6, 95.31.9), and a creation queued before events
   carried a `uid` has none, while the pre-v3 backfill set the task's uid
   to the creation's event id. So the task a creation created is the node
   with the event's uid, else, for an event without one, the node whose
   uid is the event id, else the node at the number the event names
   (`PushSubject.TaskNodeID`; a soft-deleted node counts in each step),
   and the held creation is filed under that task's current number, where
   every later change of the task, whatever uid it carries, and its
   subtree are found; a task that has taken that number since is held
   too. When a merge import gives a task the file's uid (MTIX-95.31.6), the
   uid column of its pending `sync_events`, and the `uid` inside the raw
   event of each of its held push events in `sync_quarantine`, move to the
   adopted uid in the import's transaction (MTIX-95.31.16, `carryAdoptedUID`):
   a task's unpushed events, a held creation included, never name a uid the
   task has given up. A pending event queued without a uid takes the
   adopted uid too. Pushed events are history and keep theirs; payloads
   carry numbers (`parent_id`, `depends_on_node_id`), never uids. A
   pending creation keeps the rule that its uid is its event id (ADR-003
   §2): it takes the adopted uid as its event id too, with its held copy and
   the reason of each held event that names it, unless an event already has
   that id (`renameAdoptedCreation`), so the hub's renumber-required outcome,
   which names the event id, still finds the task (`RenumberForHubRejection`).
   The carry runs under the push lock (`ImportReconcileOptions.HoldPush`) for
   every path that changes a task's uid: the merge import, the relay clone,
   and the replace of the automatic import (`carryReplacedUIDs`, for a task
   that keeps its id and title). The automatic import is skipped with a
   one-line notice while a push runs, never fails the command and leaves the
   pulled board to the next command. The carry for a merge or clone:
   a merge that adopts a uid is refused, and writes nothing, while a push
   runs, because a push in flight would otherwise mark as pushed the events
   it sent under the old uid and send the renamed creation again. Known
   limit (experimental relay, FR-21): the relay publishes `sync_events` by
   row order, so an event already published keeps its old uid on relay
   peers. An event of a task whose own creation is held is
   held by its uid alone, node or not. Any other event without a `uid`,
   or whose uid no node has any more (`mtix gc` purged the task), is
   checked by the number it names against the number each held creation's
   event names and its current number. A held event also stays held while
   the creation its reason names is held (`heldFor`), so a purge cannot
   release what a push already held. Known limit: a change made under a
   number from a local renumber, first checked after `mtix gc` purged its
   task, is not recognized. A `link_dep` or `unlink_dep` names its target by number only,
   and no record of a task's earlier numbers is kept, so while any
   creation is held, every link or unlink after the earliest held creation
   in queue order (Lamport clock, then event id) is held, with the reason
   `depends on held create of <event id> (<node>): links made while a task
   creation is held wait for it; this version names a link's target by
   number`; it is released once no creation before it is held. Any other
   event's reason names the nearest held creation: `depends on held create
   of <event id> (<node>)`. The held creations are filed under their
   tasks' current numbers, which a renumber changes (one the hub asks for
   in this push, or one another process, such as `mtix import --mode merge
   --confirm`, commits while the push runs), so `heldIndex` makes every
   decision with the index and the batch's tasks read at the same data
   version: it reads `PRAGMA data_version` on the write connection (which
   changes only when another connection commits) BEFORE it reads the held
   creations, for the push's first index before the release step and for
   every later read; it decides a batch (`decideBatch`, which reads the
   batch's tasks), then reads the version again; if it changed, it reads
   the held creations again and decides the batch again, until the version
   holds still (at most 16 reads, then the push fails and asks to be run
   again), and only then records the batch's holds. A renumber the hub
   asked for in this push marks the index stale, and the next batch reads
   it again first. Once a clock hold on a creation clears, the creation and the
   changes of its subtree go through the ordinary push, where a renumber
   by the hub re-addresses them (see "Push: renumbered creations"). A
   permanently held creation keeps its whole subtree held.
3. **Per-event validation.** Every other pending event is checked with
   `transport.ValidatePushEvent`, which runs `validator.Validate`, the rule
   set `PushEvents` applies to every event of a batch, against the store's
   clock. The batch validation inside `PushEvents` is unchanged and still
   refuses a whole invalid batch.
4. **Hold.** An invalid event is recorded in `sync_quarantine` with source
   `push`, the event JSON and a reason whose prefix gives its kind
   (`sqlite.HoldPushEvents`): `temporary: clock: ...` for the FR-18.8
   future-stamp rule, the only rule that depends on the clock; `too large:
   ...` for a payload over the cap, with its size, the limit and the field
   that makes up most of it (`validator.LargestPayloadField`: the
   update_field name, else the largest payload key, with `prompt_text`,
   `acceptance_text` and `body` reported as prompt, acceptance and
   comment); `refused: ...` for any other rule (depth, grammar, caps). The
   event's `sync_events` row stays `pending`; nothing deletes it.
5. **The rest pushes.** Only the events that are not held are sent.
   The pending reads leave out every event with a push hold (a
   `NOT EXISTS` probe of `sync_quarantine`) and continue after the last
   event read (a Lamport clock and event id cursor, reset after a
   renumber re-queues a creation), so held events never occupy a batch
   again and are passed over once per push, however many there are. A batch whose events were all
   held makes progress by holding them; one that neither sends nor newly
   holds anything ends the loop.
6. **Permanent holds stay.** A `too large` or `refused` hold is never
   validated again, and the subtree of such a held creation stays held. A field
   edit is fixed by a new edit, which emits a new event; a held creation
   has no automatic re-send in this release. No command releases or
   discards a single held event.

**Mutation-time warning.** `emitEvent` calls `warnOversizedPayload` for
every event it writes; for a `create_node` the line says the creation
will be held with every later change of it and must not be edited
to fix it, and for any other op it says to shorten or split the field. When the payload is over `validator.MaxPayloadBytes`
and the context carries a `sqlite.PayloadWarnings` collector, it records
the node, op, field, size and limit; the mutation is never refused. The
CLI installs a collector in the context of each mutation command when a
hub is configured (`MTIX_SYNC_DSN` or `.mtix/secrets`) and prints one
`WARN:` line per event on stderr after the command succeeds; the MCP tool
registry does the same per tool call and appends the line to a successful
result as a text block. The REST API, the web UI and gRPC (`mtix serve`)
install no collector, so their changes are not warned about; push still
holds their events. Imports (`store.Import`, used by `mtix import` and the
automatic import of `.mtix/tasks.json`) write tasks without sync events, so
nothing they write is pushed, held or warned about.

**Surfaces.** Push prints `push: held event <id> (<node> <op>), not
pushed: <reason>` on stderr for each newly held event, `push: released held
event <id> ...` for each hold it releases, and `held: N events not pushed
...` on stdout at the end. `mtix sync status` shows `held push
events` (`held_push_events` in `--json`); held events stay in `pending`.
`mtix sync doctor` has a `held push events` check that fails while any is
held and lists up to five as `<node> <op>: <fix> (reason: <reason>)`, the
fix chosen from the op and the reason's kind (`heldPushGuidance`: a
link made while a creation is held waits until no creation before it is
held; any other dependent resolves with the held creation it depends on;
a clock hold waits for its stamp to be within 24 h of the clock; a held `create_node` is escalated; a field edit over the cap is
shortened or split), then the list command; its `queue draining` check
leaves held events out. `mtix sync quarantine list` shows them
(`"source": "push"` in `--json`).

**Schema.** The `source` CHECK of `sync_quarantine` allows `push`. A
table created by an earlier development build with the narrower CHECK is
rebuilt once, rows kept, when mtix opens the store
(`widenQuarantineSource`); no schema version change, no protocol change,
no hub change.

## Relay publish: held events (FR-21 §6.2, §6.2a)

`internal/relay/publisher/` (`publisher.go`, `publisher_owed.go`,
`publisher_release.go`, `ahead.go`) and `internal/store/sqlite/relay_owed.go`
(MTIX-112.17.16.37.2; founder rulings DESK-1.375 and DESK-1.513). A relay peer
never receives a task whose creation the publisher has not framed, so it would
quarantine or stall on every later event of that task. The publisher therefore
holds such an event instead of framing it. No wire, MAC or epoch change.

**§6.2 (added).** The publisher frames journal rows in rowid order, except a
row that depends on a task (its own, an ancestor, or a link target) whose
creation is not framed before it (MTIX-112.17.16.37 D-hold, DESK-1.371); that
row is recorded as held before the batch is appended. A held row is released
once every creation it depends on is framed. A release run is appended in
ascending journal order and always starts a fresh segment, so the §5.7 window
never mixes it with higher-ordered records. Readers can receive a task's events
after events journaled later; within one task the order is kept.

**Mechanism.** Local table `relay_owed(event_id, seq, subject_uid,
subject_node, state)`, never synced; `DiscardLocal` clears it in the same
transaction that wipes the journal. `state` is `held` (waiting for a creation),
`releasing` (recorded as part of a release run that may be on the medium and is
not committed) or `retired` (never sent). The decision runs in journal order in
`readAndMark`: a creation counts as framed for a row when it is the row, or is
journaled before it and is framed (at or below the cursor and not owed, or in
the batch and not held). The hold is recorded with the published mark in one
transaction before the append, and the cursor advances to the last row of the
batch, held rows included, even when nothing is appended, so a held batch never
blocks the rows behind it. A delete of a task whose own creation is not framed
is retired, never sent; so is an event of a task `mtix gc` purged. A held row of
a task that is deleted here stays held until it is undeleted.

**Release.** Only held rows at or below the cursor are released, ascending, with
a creation released earlier in the same run counting as framed (a child created
under an owed root goes out with its edits in one run). The tick evaluates the
held rows on every pass; the publish after a mutation evaluates them only when
its pass framed an event of a held task. A run is appended in chunks of at most
`AheadBound(BatchLimit)` rows into a fresh segment: each chunk is recorded as
`releasing`, appended, and committed by `CommitRelayRelease` (one transaction:
`next_rs` becomes the larger of itself and the relay sequence after the chunk,
for the publisher epoch the pass read, and the rows leave `relay_owed`; a
changed epoch changes nothing and returns a conflict, and the next pass re-sends
the run). The release chunk and the ordinary batch are never both uncommitted on
the medium. Every release run starts a fresh segment: a segment that holds an
earlier run is not reused, so a run whose rows carry lower journal seqs never
leaves a segment out of order (only the recorded run, resumed, continues the
segment that holds it). `ResetPeer` returns every `releasing` row to `held` in
the transaction that changes the epoch, and `RepublishFrom` returns the
`releasing` rows above the new floor to `held` in the transaction that rewinds
the cursor, so the replay frames every creation before the edit that waited
for it and the release gate re-evaluates each row against the rewound cursor.
`RepublishFrom(rs)` re-sends every event published at or after `rs`: its floor
is the lowest journal position of all of them, because a released row is
published after rows with higher journal positions and can sit below the event
published at `rs`. It first runs one ordinary pass, which adopts a release run a
kill left on the medium and not committed, so the rewind never returns the rows
of a run whose records are already on the medium.

**§6.2a (amended items).** Adopt-by-content compares the medium with the publish
sequence:

- Item 1 (added): d is bounded by the publish batch limit, release run
  included.
- Item 3 (replaced): the i-th record past the cursor is the i-th event of the
  publish sequence: the recorded release run, if any, in its recorded order,
  then the journal events after the cursor that are not recorded as owed (held,
  releasing or retired).
- Item 4 (added): adopted release-run records advance `next_rs` and leave
  `relay_owed` in the same transaction; only adopted journal rows after the
  cursor move the cursor.
- Item 5 (replaced): "fewer than d events in the publish sequence" is a refusal
  (`RELAY_PEER_ID_CONFLICT`).

**Operator view.** `mtix sync doctor` (check `tasks peers do not hold`, also
`--json`) lists the tasks that push holds and the tasks whose events relay holds
with the same fix. For a task another machine authored it says the author's
creation has not reached this store, that it is released when it arrives (relay
clone or pull), and not to re-create it. `mtix sync relay tick` releases held
events whose creation has arrived. The check is local: it contacts no hub.

## Push: renumbered creations

MTIX-95.37. The hub keeps the first of two creations of the same number
(first-writer-wins, ADR-003 §6) and answers the second with a renumber. The
number is then the first creator's, and an event sent under it, or applied
by it, changes that creator's task. Two invariants keep the two tasks apart,
whatever kind of event follows the creation (update, claim, unclaim, status
change, comment, annotation, child creation, dependency link or unlink,
delete):

1. **No event of a renumbered creation travels under the old number.**
   - *The creation gate.* `pushLoop` reads each batch, applies the holds
     above, then defers every event that waits for a pending creation
     (`Store.EventsAwaitingCreation`, two queries per batch): an event about
     a task, or a task below it, whose `create_node` is still `pending`, and
     a link or unlink whose target is such a task. A creation waits only for
     the creations of the tasks above it. The deferred events stay `pending`;
     the loop remembers where the first one was read and reads from there
     again when the queue is drained and a batch has since moved (sent,
     renumbered or held something), so they go out in a later batch of the
     same push, after the creation is on the hub. A creation the hub never
     acknowledges (a restore collision, a push hold) is never followed by
     its events, and a batch that moves nothing still ends the loop.
   - *The re-addressing.* `Store.RenumberForHubRejection` claims the next
     free number, moves the subtree (`RenumberSubtree`, now also for a task
     soft-deleted locally) and, in the same transaction, requeues the
     creation and rewrites every `pending` event of the subtree:
     `node_id` by the uid of each event (by number prefix for an event
     without a uid), the `parent_id` of each child's creation, and the
     `depends_on_node_id` of every link or unlink that points into the
     subtree. An event with another `sync_status` is hub history and is not
     rewritten. A second rejection of the same creation, after a push that
     failed midway, finds the task by uid and moves the events again.
2. **Pull never applies an event to a task whose creation is pending here
   by number.** An event with a uid resolves by uid only (`resolveNodeRef`),
   so it finds no task of another uid. Every other place where apply names a
   node by number goes through one check, `refusePendingNumber`, which asks
   `pendingCreationSQL` whether the number, or any task above it, belongs to
   a task whose own `create_node` is still `pending` here: the number of an
   event without a uid (a client at 0.5.3 or older) and the fallback source
   of a link, a creation's `parent_id` and its own number (`refuseHeldNumber`,
   instead of being dropped as applied), and a link's or unlink's
   `depends_on_node_id`. The event fails with
   `ErrNumberHeldByPendingCreate`, which is not `ErrNotFound` (a delete
   treats that as nothing to do). It is quarantined, source `pull`, and the
   quarantine retry applies it once the local task has moved. A number held
   by a task the hub already knows keeps the first-writer-wins no-op. Push's
   creation gate reads the same predicate. An event whose uid, parent or link
   target belongs to a creation that is in the quarantine is quarantined
   behind it (`ErrBehindQuarantinedCreate`, checked by
   `Store.QuarantinedCreateBehind` at ingest and at retry), whatever its op;
   it is never applied as a no-op (a delete of a task not yet held) or
   dropped, and the retry, in Lamport order, applies it after the creation
   or keeps it queued while the creation cannot apply.

*ADR-006 (protocol 2).* Protocol 2 supersedes the re-addressing and the by-number
fallback of 2, not the guarantees: a renumber stops rewriting events and emits a
`rebind{uid, display_path}` identity event, link payloads carry both tasks'
uids, and every event keys on its uid, so the by-number fallbacks go away
with the cutover. The creation gate stays as delivery ordering, since the
hub's per-event outcome for a creation decides what happens to the events
that follow it. Until a hub is cut over, this section describes the
behaviour of every client.

Limit: events a client from before MTIX-95.37 already pushed under an old
number stay on the hub (the log is append-only). A fresh `mtix sync clone`
of such a hub applies each event in its own savepoint
(`applyCloneEvent`, `cmd/mtix/sync_clone_orphan.go`) and quarantines an event
whose apply fails with not found, a creation whose parent task is absent, or
a `link_dep` with a missing end (`linkDepEndMissing`)
(`source` pull, reason starting `clone origin: orphaned dependent event`,
then `, node not found`), in the batch's transaction. Before each apply the
clone runs the pull's rule for events behind a quarantined creation
(`refuseBehindQuarantinedCreate`): an event about a task whose creation is
quarantined is held with the same marker and a reason ending `, held behind a
quarantined creation`, never applied as a no-op, and applies after the
creation on retry in Lamport order (a delete is not lost, the task is not
resurrected); any other apply failure still fails
the clone. A resumed clone (`--resume`) keeps the orphans earlier batches
quarantined (`resetCloneState`); a fresh clone clears the quarantine first.
Before it ends the clone retries the quarantine once, so an orphan whose
creation came later in the log is applied. The clone prints the orphan count,
every pull retries the events, `mtix sync doctor` names them and prints the
acknowledge command, and a resumed clone records each orphan once
(MTIX-95.37.1).

## Push lock (single-flight per CLI)

`internal/sync/pushlock` is a filesystem advisory lock at
`.mtix/.pushlock`. Two concurrent `mtix sync push` invocations on the
same project: the second returns `pushlock.ErrLockHeld` and exits 0.
This prevents two processes on the same machine from racing on the
sync_events queue.

The daemon and an interactive `mtix sync push` cannot conflict because
the daemon holds the lock for the duration of its push pass.

## Daemon

`mtix sync daemon` runs `runOneDaemonPull` on a fixed interval
(default 30s). Each tick is a full `mtix sync pull`: the same tuple
cursor, saved with each batch, and the same late-event sweep. It does
NOT push by itself — pushes happen via the
normal `mtix sync push` invocation (either manual or via the pre-push
hook).

The daemon writes a PID file at `.mtix/.daemonpid` (mode 0600). Liveness
is checked via `syscall0()` (`syscall.Kill(pid, 0)` on Unix, SIGINT on
Windows as best-effort). Stale PIDs are auto-cleaned.

## State machine (sync_status, local only)

```
pending  -- on emit
   |
   v  push succeeds (event_id accepted by hub)
pushed   -- terminal
```

A pending event push holds (see [Push: held events](#push-held-events))
keeps `sync_status = 'pending'`; the hold is the `sync_quarantine` row
with source `push`, and pending reads leave it out.

Pull operations do NOT touch `sync_status` on the local row; they INSERT
into `applied_events` to dedupe future re-pulls. Events that the local
CLI itself emitted go pending → pushed; events received from other
CLIs are recorded in `applied_events` and the corresponding mutation is
applied to the canonical tables.

## Backup

`mtix sync backup --output FILE` wraps `pg_dump` with one `--table`
for every table the hub migrations create (`migrations.Tables()`), plus
`--no-owner --no-privileges --strict-names`: every table name must match
a table, so a hub that lacks one fails the backup, leaves no file and
points at `mtix sync init`. The connection uses the same TLS settings
as sync, and mtix creates FILE (mode 0600, refusing a path that exists)
before `pg_dump` writes to it.

The dump holds the tables and their data, not the mtix functions and
not any privilege (`--no-privileges`). A trigger definition in the dump
names a function the dump lacks, so each `CREATE TRIGGER` fails during
the `psql` replay (the append-only row triggers of migration 006, the
TRUNCATE guards of 016, the restore-epoch stamp trigger of 017). `psql`
prints those errors and carries on unless it runs with `ON_ERROR_STOP`,
so a restore that looks complete leaves a hub with no append-only
triggers and no restore-epoch stamp until `mtix sync init` runs, and no
syncing role holds any grant. The triggers do not refuse the restore:
the rows load before any trigger exists. The restore runbook is: restore
the dump into an empty database with `psql`, connected as the role that
will own the sync tables; run `mtix sync init` as that role, which
recreates every function and trigger the migrations define;
confirm with the `hub-triggers` check of `mtix sync
doctor`, which verifies the function and trigger sets, that every
trigger executes the function its migration binds, and that every
trigger is enabled (`tgenabled` `O` or `A`); grant each syncing role
its least-privilege list again (see SECURITY-MODEL.md); then run `mtix
sync mark-restored`. See the user manual, "Backup and restore".

## See also

- [SYNC-DESIGN.md](SYNC-DESIGN.md) — architectural overview, FR-18
  requirements, decision log.
- [SECURITY-MODEL.md](SECURITY-MODEL.md) — trust boundary, threat model,
  known limitations.
- [docs/audit/MTIX-15-audit-pass2.md](audit/MTIX-15-audit-pass2.md) —
  security audit evidence table with file:line references to every
  test that proves a requirement.
- Source landmarks:
  - `internal/sync/validator/validator.go` — pre-flight validation
  - `internal/store/sqlite/sync_emit.go` — event emission
  - `internal/store/sqlite/sync_apply.go` — idempotent apply + LWW
  - `internal/store/postgres/transport/push_pull.go` — wire push/pull
  - `internal/store/postgres/transport/late_events.go` and
    `cmd/mtix/sync_pull_sweep.go` — late-event sweep of pull
  - `internal/store/postgres/transport/migrate.go` — single-flight
    migration
  - `internal/sync/redact/redact.go` — DSN scrubber + panic Recover
