---
description: "Set up, use, verify and recover the MTIX sync hub, the shared Postgres database that carries tasks between machines. Use when configuring a hub from zero, creating least-privilege database roles, sourcing the hub credential, running the push-then-pull routine, reading mtix sync doctor output, or recovering from a sync failure (quarantined or held events, a pending queue that never drains, workflow state an older pull reverted, a hub restored from a backup)."
---

# MTIX — Sync Hub

The hub is a Postgres database that you and your teammates' agents push task changes to and pull each other's changes from. Each machine keeps its own local store; the hub carries the event log between them. This skill is the full runbook: requirements, setup from zero, daily use, verification, troubleshooting and recovery. The short routine is in the managed SYNC section of `CLAUDE.md` and `AGENTS.md`.

## Replicated annotation and workflow data

Protocol 1 delete events record the display path at deletion and whether the operator requested a cascade at that root. Each event tombstones only its own target on replay. Treat a legacy delete with an empty payload as evidence for that target alone.

Structured decision comments travel in the journal. Each checkout rebuilds its
decision index from those events and keeps its own first-seen times and
acknowledgements. A fresh checkout establishes its baseline when a clone or
pull reaches the hub head. A relay-only checkout waits for an empty drain.
After an upgrade from 0.5.x, a board has no decision index until this build's
first write. Until then decision lists, key lookups and counts read as empty
(not an error), so decisions synced in earlier are not listed yet, and
`decisions show` of one id reports not found. Any sync apply or edit builds the
index from the journal. A raise, answer, outcome, withdraw or acknowledgement
first brings the index up to date with the journal (it builds the index, or
indexes journal rows not yet indexed), so its key, rate-limit and card checks
see every decision already in the journal.

After discard, replace-import drops or inbox recovery, the decision index is rebuilt
from the surviving journal in the same transaction. Restoring a database snapshot
checks the index on the first write after open. If an older client rewrites the journal while
a store is open, its next write checks the index. A board-only export carries no decision journal.
A private export or salvage file can restore the addressed decision comments it contains.
Reindexing sends no messages and preserves local acknowledgements.

New comment events carry the annotation identity, creation time, addressee and
resolved state. Push then pull (or clone a fresh checkout) preserves these fields;
resolving or unresolving updates the original annotation and does not deliver a
second addressed message. Concurrent snapshots of one annotation use the largest
Lamport clock, then event ID, so late delivery cannot undo a newer resolution.
Exports retain the addressee and resolved state as real annotation data.

New status-transition, claim and unclaim events carry the stored `closed_at`,
including an explicit null. Rerun invalidation and reset therefore retain the same completion time as
the source checkout instead of deriving a different value from the rerun event.
Events without this optional metadata still apply with their legacy behavior.
Older events that never recorded resolution or original annotation identity
cannot reconstruct those missing values. Upgrade participating clients before
relying on the new metadata. Older readers ignore the metadata and show a
resolution as an extra copy of the original comment. This change does not repair
already-applied history or normalize away differences during verification.

An addressed comment created before annotation metadata was carried has a
different annotation ID on its source and clone. Resolving it with a newer
client leaves one unresolved legacy row and one resolved source-ID row on the
clone; both retain the text, author and addressee. In the reverse direction,
resolving the legacy row on the clone leaves the source row unresolved and adds
a resolved row with the legacy event ID on the source. Old events still apply, but
this change does not provide pre-upgrade convergence. Legacy identity migration
is tracked by MTIX-112.17.16.20. Do not guess which rows to merge from matching
text or timestamps.

Current-client backfill carries available annotation identity, author, creation
time, addressee and resolution, plus the stored completion time even on an open
rerun task. An original annotation `id` that is absent cannot be recovered;
backfill allocates a fresh event identity. A missing or invalid `created_at` uses
the node creation time, and a missing `author` remains empty. These limits do not
change the separate old-journal identity residual in MTIX-112.17.16.20.

## CLI read freshness

CLI board reads retry a busy local sync lock briefly, with a total wait budget of
500 ms. If ownership becomes available during the retry, auto-import checks the
board normally. Persistent contention lets the command read the local cache but
marks JSON responses with `"stale": true` and
`"stale_reason": "sync_lock_busy"`. Object responses retain their existing fields;
array, scalar and null responses are wrapped as
`{"data": <original response>, "stale": true, "stale_reason": "sync_lock_busy"}`.
Fresh reads keep their original shape and omit these fields. One possibly stale
notice also goes to stderr, including protocol and daemon startup when `--json`
is supplied. CLI JSON stdout remains one valid response.

These fields describe read responses only. Successful mutation acknowledgements
omit `stale` and `stale_reason`; their absence on an acknowledgement does not
verify cached read freshness. When a write succeeds despite busy auto-import
ownership, one completion notice says the write succeeded and must not be
repeated. Follow that notice: never repeat a successful write. When the write
itself fails, no completion notice claims it succeeded. A later export or cleanup
error does not undo a successful write.

Check freshness before using task state or assembled context to take an action.
When stale is true, retry the same read after the current owner finishes. Never
delete, replace or unlink `.mtix/data/sync.lock` to bypass its owner, and do not
use `mtix sync --fix` to force a fresh read: it rewrites the pulled board from the
local cache. These fields describe sync-lock contention only; still follow any
other auto-import refusal or warning. Commands that skip automatic import,
including `mtix sync status` and `mtix sync doctor`, do not make this check.

## Automatic export activity

An unchanged board keeps `.mtix/tasks.json` bytes, mtime and `exported_at`,
including across idle daemon ticks. Treat these as publication metadata, not a
daemon heartbeat. A real content change publishes the new snapshot once;
pending export recovery still completes when the file already matches.
`sync_export_completed` is Debug-only: use `--log-level debug` to inspect actual
publications. Quiet idle ticks produce no completed-publication record.

## Board identity

New boards created by `mtix init` have one UUID followed by a newline in
`.mtix/board-id`. Commit this file with the board and preserve it when cloning;
it is board data outside `config.yaml`. The tested v0.5.4-beta configuration
writer preserves its bytes. Existing boards are not assigned an identity by
pull, doctor or another background command. Do not manufacture or merge IDs
by editing the file; setup and explicit rekey recovery are planned separately.

A successful `mtix sync pull` records the hub's project prefix and first-event
hash through its existing authenticated connection. Successful relay attach
records the verified relay ID. These observations live in operator-local state
for the checkout, outside committed configuration. A successfully observed
missing hub row or empty hash clears the current observation to unknown; a
failed lookup preserves the previous observation. Recording is best-effort: if it
fails after the pull or attach succeeded, the command prints a WARN and still
succeeds.

Grant matching defaults to board ID alone. The operator-local
`inbox.strict_board_identity` setting defaults to false; when true, matching
also requires the same known hub identity. An unknown identity never matches
in strict mode. This release reads the setting and existing confirmations;
setup, reconfirmation, rekey and the host-setting command are planned and do
not create or update grants here.

`mtix sync doctor` checks the local identity without an additional identity
connection. For a hub board, multiple identities fail the `board.id` check;
a missing `.mtix/board-id` or a hub identity no pull has recorded yet is a
warning (run `mtix sync pull` to record it); a hub identity a pull observed as
missing or empty fails with `mtix sync init` as its fix.
A changed recorded hub identity warns through `board.hub-identity-changed`
and names the planned reconfirmation and strict-setting options. The warning
does not perform either action. Resolve a reported identity disagreement with
the board owner; preserve existing confirmations until explicit recovery is
available. Text and JSON reports carry the same status and guidance.

A board also carries a sticky hub-connected mark that records the first
evidence of a hub or relay: sync or relay keys in `.mtix/config.yaml`, a DSN in
`.mtix/secrets`, a hub or relay event applied to the board, or a DSN taken from
the environment by a sync command that actually connected. A DSN that is only
exported in the shell never marks a board. The mark stays set when the keys or
credentials are later removed, because the board has already exchanged events.
The mark is stored the first time `mtix doctor` or `mtix sync doctor` finds evidence (sync or
relay keys, a secrets DSN or an applied-event record), or the first time
`mtix sync init`, `clone`, `pull` or `push` connects to the hub. A hub event
applied to the board also stores it. `mtix sync relay attach`, `mtix sync status`
and a failed connection do not store it; until one of the others happens,
nothing is stored.
Older mtix builds do not set it, so any applied-event record is also treated as
evidence and sets the mark. `mtix sync doctor` shows it as `board.hub-mark` with
its source in text and `--json`. A command to clear it, at an interactive
terminal only, is planned and does not exist in this release.

### Experimental host dispatcher

The host dispatcher is experimental and disabled by default. An operator can
opt in with `mtix dispatcher run --experimental`, or explicitly install its
per-user service with `mtix dispatcher install --experimental`. Use
`mtix dispatcher status`, `mtix dispatcher stop`, `mtix dispatcher start` and
`mtix dispatcher uninstall` to inspect and manage that service. On macOS stop
unloads the launchd job and start reloads its installed plist, so KeepAlive does
not restart a stopped service. These commands
work outside a project. Agents should retain their normal inbox routine and
must not install or migrate services on their own.

Registration records a checkout as listed-only routing, bound to its local
store instance. Routing metadata errors produce a warning after the session
commits; registration, listing and unregistering remain available. Resolve the
checkout error shown by doctor, then register again to retry routing. A listed-only board receives the local wake scanner;
it makes no hub connection and runs no user-hook pass. Enrollment is an
explicit, checkout-scoped service API for later setup integration: there is
no public enrollment command in this build. Listing, a board identity copied
into a worktree, an agent confirmation and a manual pull never enroll a
checkout. Existing per-project daemons and listeners retain their duty until
explicit migration; do not remove them as part of trying the experiment.

Worktree enrollment compares annotation addressees and exact completion times
(`closed_at`), including a missing value. A fully pushed current-client addressed
comment and rerun retain those values on the hub clone. Annotation IDs and
annotation creation times remain excluded because older events may use
different ones. A node's creation time (`created_at`) is compared: a pull
stores it from the create event's own time, not the pulling machine's clock.
A node's update time (`updated_at`) stays excluded: a local write stamps it
from a clock reading taken apart from its event's time, and some local writes
move it with no event at all (the auto-block when a dependency is added or a resolved blocker is
reopened; and
removing a dependency, which moves the source node locally while its unlink_dep
event does not carry that move), so a clone, which derives it from the latest
applied event, can differ. A node that a derived auto-block or auto-unblock
changes while an event is applied still takes the applying replica's own time
for `updated_at` (MTIX-112.17.16.33), so replicas can differ there too.
A `created_at` refusal that names only that field, on a board whose create
events came from an older build, is a one-second difference at a second
boundary (the older event carries its time separately from the stored
`created_at`); it is not lost work. Recover as for any refusal: use the
refusal's printed `accept-hub` digest, which enrols the hub's value.
Changed-since filters (`--changed-since` on list and search) compare
`updated_at`, which a pull now takes from the author's time, so a teammate's
edit made before your last poll but pulled after it no longer shows as recent:
poll after pulling, or use a window that covers the pull lag.
An old backfill without an addressee or an old workflow event without the
completion time can therefore refuse, naming `annotations` or `closed_at` in
the report. Keep the copy using the refusal's printed `mtix backup <path>`
command. Re-entering a value the store already holds emits nothing; if you
intend to drop that difference, retry the enrollment service with the printed
`accept-hub` digest. It keeps the old store in an aside directory and a backup,
enrolls the hub's values, and reports lost fields on nodes this store's own
journal touched, with a doctor warning until its record is cleared. This is the
existing service API; no public enrollment command ships in this build.

A defer wake time (`defer_until`, set by `mtix defer --until`) stays on the
machine that set it in this build: a local defer travels as a status change,
so the hub and every other machine hold the node as deferred with no wake
time. Replicating the wake time is planned, not shipped. Enrollment therefore counts `defer_until` as a real
difference: a store with a local wake time refuses and the report names
`defer_until`. Keep the copy using the printed `mtix backup <path>` command.
If you accept the hub's values, re-run `mtix defer <id> --until <time>` on
the machine that should wake the node afterwards, because only that machine
holds the wake time.

A terminal transition (done, cancel or invalidate) whose event carries no
`closed_at` (from a build that did not yet carry the completion time in its
event, or a plain terminal transition that backfill or status repair of a
legacy winner emits) stamps `closed_at` in the store from one clock
read and in the event from a second. When the two reads fall either side of a
second, the hub clone's `closed_at` differs from the store's by one second, and
enrollment accepts that one case. It does so only when the clone took its
completion time from such an event that carries no `closed_at`, both sides hold
the same terminal status, and the two times are at most one second apart. It
cannot tell this skew from a real change of one second or less to the same
completion time on that node, so it accepts that as well; the node's status and
every other field still compare exactly. A longer gap, an event that carries its
own `closed_at`, another status or a missing value still refuses and names
`closed_at`.

The accepted case is silent on purpose: enrollment does not list or report the
stamps it excuses, and its result has no field for them. The record matters only
for legacy events that carry no `closed_at` snapshot, such as a plain 0.5.4 done.
An event that carries a `closed_at` snapshot is never excused, even when the gap is one second or less.
Events written by 0.6.0 and later carry the snapshot, with one exception: status
repair of a legacy winner emits a terminal event without it, and that stamp is
still excused when the other conditions hold. Treat any other `closed_at`
refusal as a real difference, not as clock skew.

A soft-deleted node is never excused: enrollment compares its `closed_at`
exactly, so a plain 0.5.4 done that crossed a second still refuses and names
`closed_at`. This is the intended fail-closed rule, because enrollment cannot
tell that skew from a changed stamp on a node nobody is looking at. Follow the
printed fix.

Only enrolled checkouts contact the hub under `sync.hub_contact`: activity,
interval or manual. Activity lets an idle scale-to-zero database sleep; interval
keeps it awake, and manual makes no automatic hub contact. Contact costs apply
per enrolled checkout; see the `sync.hub_contact` policy for activity windows
and interval settings. The scanner itself adds no hub contact. Each enrolled
checkout uses that checkout's own real 0600 `.mtix/secrets` file; inherited
`MTIX_SYNC_*` variables are removed at host startup and from pull children;
only the checkout DSN is supplied to that checkout's pull.
Never print, copy between checkouts, or commit that file. An unenrolled hub
worktree is not pulled, and a manual pull into it does not enable a live wake.
Without an installed harness route, events remain in the durable inbox.

Each pass revalidates store identity and worktree metadata. Pull and user hooks
share `dispatch.lock`; contention leaves them for the next pass while local
scanning continues. Keep the lock files intact. One protected operator-local
lock keeps a single host process per OS user. Enrollment changes retain source
and time operator-locally and publish only a neutral board activity line.

A 0.5.x per-project service (the `mtix daemon` unit or a running per-project
daemon) keeps pull and hook duty for its board until that board is migrated.
While one is live the host dispatcher runs only the wake scanner for the board:
it makes no hub pull and runs no hook pass, so nothing fires twice, and it
never writes the daemon's PID file. A PID file whose pid now
belongs to another program, including another mtix command (such as
`mtix daemon status`) or another project's daemon, is stale and does not count:
only this project's `mtix daemon` (or `mtix sync daemon`) counts. The project is
the one the daemon serves: the nearest directory holding `.mtix` at or above the
daemon's working directory (a `-C` value has already moved the daemon there, so it
is not read from the arguments), compared with this project after symlinks are
resolved. A daemon whose working directory cannot be read (as on macOS)
counts as live, the safe side. An installed per-project unit also keeps duty while its
daemon is briefly down, so the host never fires in a supervisor restart gap. A unit
entry that cannot be read (a dangling link, a directory, a file without read
permission) is skipped and never stops any board; `mtix doctor` reports it as the
`dispatcher.legacy-unit-scan` row (warn, `--json` data `unreadable_units`; its fix is one `ls -l`
command over the listed paths, safe to paste into a shell as it stands, and the row detail says that
repairing or removing an entry is the operator's decision). Both start orders are
safe: a daemon that starts after the dispatcher is seen on the next pass.
`mtix doctor --json` reports `dispatcher.legacy-service` (warn) with
`daemon_live`, `daemon_pid` and `unit_installed`; its fix is `mtix daemon uninstall`, run by the
operator inside that project; it unregisters the per-project service and removes
its unit. Run it only on the operator's instruction, because this build has no
migration command that enrolls the board afterwards (it ships in a later build).
Do not stop, uninstall or migrate the service yourself.


**Daemon service verbs.** `mtix daemon stop` stops the installed daemon service and keeps it stopped until `mtix daemon start`: on macOS it disables the launchd job and unloads it (KeepAlive cannot restart an unloaded job), on Linux it runs `systemctl --user disable --now`, and on Windows it ends the running task instance and disables the task. `mtix daemon start` re-enables and starts it (on macOS it restarts a running one, so it also picks up a replaced binary). `mtix daemon uninstall` ends a running instance, unregisters the service and removes its unit; it succeeds when nothing is installed and fails on any other error. `mtix daemon status` prints `running` and exits 0, or prints `stopped (not running, or no service is installed)` and exits 1. The `mtix doctor` row `daemon.service-stopped-live` warns when the service manager reports the service stopped while a daemon of this project still runs (if a foreground `mtix daemon` or `mtix sync daemon` is running, end it where it runs (Ctrl-C in its terminal, or close that terminal) first; then the fix `mtix daemon stop && mtix daemon status` (that status step exits 1 and prints `stopped`: the expected result after a stop), and `mtix daemon uninstall` only if the daemon keeps running; never end a process by pid); it appears only when a launchd or systemd unit file is installed, and there is no such row on Windows. Run these only on the operator's instruction.

`mtix doctor --json` exposes `dispatcher.host`, `board.enrolled` and, for a hub
worktree, `board.worktree-unenrolled`, including enrollment history. These checks
never enroll a checkout, including with `--fix`; setup remedies await setup
integration. `skew.dispatchers` reports incompatible dispatcher heartbeats.
launchd KeepAlive and systemd Restart=always can restart an idle dispatcher
after a validated executable change. Foreground and Task Scheduler runs keep
running and record a skew alert; stop and start the service explicitly.

## Daemon ownership

`mtix daemon` and `mtix sync daemon` share a lifetime OS lock at `.mtix/data/sync.daemon.lock` (flock on Unix, LockFileEx on Windows). A concurrent start exits cleanly while the owner keeps running. `.mtix/sync.daemon.pid` is diagnostic: stale or missing PID content cannot grant ownership. The PID is published only after acquiring the lock and removed only by its matching owner while the lock is held. Normal exit and process crash release the OS lock; the lock file stays in place so existing descriptors keep using the same inode. Other filesystem or OS errors are reported. Do not delete daemon lock files to force a second instance.

## Named locks and dispatch contention

Push and dispatch coordination use `.mtix/data/sync.push.lock` and `.mtix/data/dispatch.lock`. Both require a real data directory and regular lock file owned by the effective OS user; symlinked directories or lock files, Windows reparse points and wrong object types are refused. Do not remove, replace or unlink a lock file to bypass its owner. If acquisition is refused, stop project writers and ask the operator to restore a real, correctly owned local data directory without discarding its data.

Each daemon pass takes `dispatch.lock` before pending-mirror recovery, hub pull, relay and hook dispatch, then releases it before waiting. A contended pass remains alive and retries at its existing cadence; it performs none of that work while another dispatcher holds the pass lock. This differs from a duplicate daemon start, which remains a clean no-op under the separate lifetime `sync.daemon.lock`. The legacy `mtix sync daemon --dispatch-hooks` spelling uses the same pass lock; the daemon without that flag still locks its pull/relay pass.

`mtix sync doctor` reports the local `data filesystem` check in text and JSON. Known network or FUSE mounts produce a passing WARN with local-disk recovery guidance; a failed or unavailable classifier also warns without claiming reliable locking. Only recognized local disk filesystem names (apfs on macOS; ext, xfs, btrfs and similar on Linux) pass; any other name also warns, because an unrecognized filesystem is not a locking guarantee. On Windows the filesystem cannot be classified, so this row always shows a WARN (classification unavailable); it cannot be cleared, it does not fail the doctor, and it does not mean the store is unsafe. The check performs no network contact of its own; the doctor's existing hub checks still contact the hub and can fail independently. Existing unsafe-filesystem write refusal remains in force. Give each machine its own local `.mtix` and use the hub to share changes.

## Push lock contention

A normal `mtix sync push` that drains its eligible queue releases the push lock, checks for committed arrivals, and reacquires before reading and pushing again. It performs at most three passes. An event arriving after the final pass stays durably pending and is not marked pushed; `mtix sync status` shows its pending count. Run the next explicit `mtix sync push` to deliver it. Held, unresolved deferred or no-progress work does not trigger fruitless repeat passes. `--force` keeps its single lock-free pass, and hook mode keeps its transient-error warning behavior. A contender exits successfully with its event still durable; holder delivery is not promised at the cap. Other non-pusher owners include automatic import, `mtix sync backfill`, and merge-import UID adoption; each can hold the push lock without pushing, so work skipped under any of them remains pending for the next push. The daemon remains a pull/dispatch loop and does not autonomously push these events unless a configured hook invokes push.

## Daemon log retention

Idle daemon ticks leave an unchanged mirror's bytes, `exported_at`, mtime and
inode intact, including after restart. Debug-only `sync_export_completed`
messages describe actual automatic publications; routine idle ticks produce no
export-success lines at the default log level. Direct explicit exports retain
their timestamp contract.

The daemon also writes its own log, `.mtix/logs/daemon.log`, through a built-in
size-capped rotator, so this log needs no administrator setup on any platform.
It rotates at `daemon.log.max_size` (default `10MiB`; a whole number of bytes or
a number with a `KiB`, `MiB` or `GiB` suffix, from 64KiB to 1GiB) and keeps
`daemon.log.keep` rotated files (default `5`, from 1 to 100), named
`daemon.log.1` (newest) to `daemon.log.N`. Together the files never exceed
max_size x (keep+1), 60 MiB by default. They are owner-only (mode 0600) and
mtix never follows a symlink at those paths. Change the bounds with
`mtix config set daemon.log.max_size 5MiB` and `mtix config set daemon.log.keep 3`,
then restart the daemon (`mtix daemon stop`, then `mtix daemon start`); a
restart also removes rotated files numbered above the new keep. A successful
automatic export writes nothing to this log at the default level. The
supervisor capture files described next now hold only output printed outside the
logger, and crash output.

`mtix doctor` always includes the `daemon.log.rotation` row. It passes, and says
that no daemon own log has been written yet, while the daemon has logged
nothing (a healthy daemon at the default level may never log). It warns, in
text and `--json`, when the log files together exceed max_size x (keep+1),
when a rotation or open failure is on record (the daemon records it in
`.mtix/logs/daemon.log.rotation.json`, which the next successful rotation
removes; while the file cannot be opened the daemon writes its log lines to
stderr, which the supervisor capture holds), or when `.mtix/logs` or a log file
is not a real directory or regular file. The row carries the byte totals and a
fix made of commands computed from the current settings; `--fix` never deletes
logs. To verify, run `mtix doctor --json` and check that the
`daemon.log.rotation` row has status `pass`. If it warns, run its fix, then run
doctor again until it passes. The deprecated `mtix sync daemon` alias writes the
same capped log; only one daemon runs per project, and only the process that
holds the daemon lock rotates the files.

An automatic export of a board whose exported content has not changed since
the last publication does no whole-board work: it does not export the store,
decode or validate `tasks.json`, compute the export hashes, or (on Linux and
macOS) read and hash `tasks.json` for the pulled-board check, and so holds the
sync lock only briefly. The store keeps a change counter that every write to
exported content (tasks, dependencies, agents, sessions, history) moves, and
each publication records the counter with the hashes and the identity of the
file it wrote: its size, modification time, change time, inode and device. The
pass trusts that record only while all of them and the stored hashes still
equal it. Tools that keep the modification time (rsync -t, cp -p, touch -r, an
archive restore) cannot restore the change time, and a file renamed into place
is another inode, so they are noticed. Any doubt (a changed, replaced or
missing mirror or hash file, a different mtix build, a record that does not
read back or was written by an earlier build, an import) makes the pass a full
one, which reads and hashes the mirror as before and records the board again.
Where the platform gives no change time or file id (Windows), or the recorded
times have no sub-second part (a filesystem with coarse timestamps), the record
cannot prove identity: the pass reads and hashes `tasks.json` and compares the
hash with the recorded one, which still skips the store export for an unchanged
board but costs that read. Residual, on the identity route: a write that
restores size, modification time and change time together can escape the
pulled-board check. That needs a clock change or raw device access, or, on a
Linux kernel whose change times have the coarse tick of a few milliseconds
(before multigrain timestamps), an in-place same-size write with the
modification time put back inside the same tick as the publication, or an
inode number reused within that tick. An in-place rewrite between the rename
and the final stat is caught, because the published bytes are hashed before
the record is written. If a foreign board did escape, the next export pass
that sees changed local content overwrites that mirror, so its changes are
lost. Nothing needs configuring and `mtix sync status` is unchanged.

On macOS, launchd captures stdout and stderr in `.mtix/logs/daemon.out.log` and
`.mtix/logs/daemon.err.log`. This capture is unbounded unless an administrator
configures retention; mtix does not rotate it. Linux's generated systemd user
service uses the journal instead. Windows Task Scheduler has no mtix-managed
log-retention guarantee.

`mtix doctor` adds `daemon.logs` when either project log exists: it warns above
10 MiB (10485760 bytes) per file, passes at or below that boundary, and omits the
row when both are absent. Text and `--json` include filenames, byte counts and
operator remedies. Inspection errors and nonregular files warn for manual
inspection. Symlinked logs report `symlink, not inspected`: doctor does not
follow the link or claim a size. It reads file metadata only; `--fix` does not create, truncate,
rotate or delete these logs. This check does not measure the system journal.
Preserve any needed records before enabling retention.

**macOS native policy (administrator required).** Install a root-controlled
`/etc/newsyslog.d/mtix-daemon.conf` using actual absolute project paths and the
service user's `USER:GROUP`. The example paths must contain no whitespace;
verify the installed `newsyslog.conf(5)` syntax for your paths before use.
The columns below are path, owner, mode, archive count, size in KiB, time,
flags, PID file and signal:

```text
/absolute/project/.mtix/logs/daemon.out.log USER:GROUP 600 3 10240 * - /absolute/project/.mtix/sync.daemon.pid 15
/absolute/project/.mtix/logs/daemon.err.log USER:GROUP 600 3 10240 * - /absolute/project/.mtix/sync.daemon.pid 15
```

This retains three archives per file and sets a rotation threshold of 10240 KiB.
Newsyslog checks whether that threshold is reached; doctor warns strictly above
10 MiB. See `newsyslog.conf(5)` for the columns and `newsyslog(8)` for invocation
options; `-` is the supported no-special-processing flags placeholder.
Signal 15 is SIGTERM: the daemon exits and launchd's KeepAlive restarts it,
briefly interrupting service and reopening the capture files. The two entries
use the same PID-file path and signal: newsyslog defers signaling until all
selected rotations finish and sends one SIGTERM per invocation for that pair.
When both files rotate in that invocation, one restart reopens both; separate
invocations can each restart the service. A rename alone,
or rotation with signaling disabled, leaves inherited descriptors writing to
the old file. mtix publishes its own `.mtix/sync.daemon.pid` after acquiring the
ownership lock, but a crash can leave a stale PID; PID reuse could signal an
unrelated process. An administrator must trust the board directory and PID
file, verify the live service identity before enabling this policy, and resolve
stale PID files before invoking rotation. This is not a stale-PID-proof policy.
Do not use an unsupported newsyslog `R` configuration flag.

After installing and checking the configuration, run
`sudo /usr/sbin/newsyslog -f /etc/newsyslog.d/mtix-daemon.conf`.
Confirm the system's periodic newsyslog job includes `/etc/newsyslog.d/`.
A periodic size policy is not a hard byte cap: files may exceed the threshold
between runs, and retained archives add to disk usage.

**Optional file policy where logrotate is installed.** Configure the following
in administrator-controlled `/etc/logrotate.d/mtix-daemon`, substituting the
real paths and service user/group:

```text
"/absolute/project/.mtix/logs/daemon.out.log" "/absolute/project/.mtix/logs/daemon.err.log" {
    su USER GROUP
    size 10M
    rotate 3
    copytruncate
    missingok
    notifempty
}
```

Then run `sudo logrotate /etc/logrotate.d/mtix-daemon` and arrange its periodic
scheduler. `copytruncate` preserves open descriptors but can lose records
written between copying and truncating. This also is a periodic threshold,
not a strict byte cap. Choose one file-rotation policy, not both.

**Linux journal policy (host administrator).** In a journald drop-in such as
`/etc/systemd/journald.conf.d/mtix-retention.conf`, set:

```ini
[Journal]
SystemMaxUse=100M
RuntimeMaxUse=100M
SystemMaxFileSize=10M
RuntimeMaxFileSize=10M
```

Apply it with `sudo systemctl restart systemd-journald`. These limits affect
the host's journal, not just mtix; coordinate with the host administrator.
Persistent and runtime storage have separate budgets. Only archived journal
files are removed to reclaim space; active files can keep usage above a target,
and vacuuming the journal does not rotate the project's `.mtix/logs` files.

## Pending mirror exports

Mirror exports read nodes, dependencies, agents and sessions from one read-only WAL snapshot, allowing writers to commit while the export reads. The mirror file and its conflict baseline describe that same snapshot; publication writes the file before its hashes. A write committed after the snapshot is handled by a later export.

The daemon's tick and debounced mirror exports take turns. A waiting export picks up changes committed after the previous snapshot. A writing command that finds the mirror sync lock held by another process saves its database change and defers export without waiting for that process. New clients keep one coalesced pending-export record in the local database metadata, advancing a monotonic generation on every mark, including when already pending. The cutoff is committed before the board snapshot; only a fully published snapshot is retired, and later requests keep their own oldest age. The record survives process exit and restart. Its fixed size does not bound SQLite WAL size, and marking still requires one guarded FULL-WAL transaction: it adds no request file or directory fsync per commit. Long-running interfaces mark before debounce and still trigger if marking fails; the small commit-to-hook and CLI commit-to-post-run windows remain.

`mtix sync status` and `mtix sync doctor`, including `--json`, read pending mirror exports without draining or importing. They show count, oldest timestamp and age in seconds (`pending_exports.count`, `oldest_at`, `oldest_age_seconds`). With new clients the logical count is zero or one, not the number of mutations; unmigrated legacy `.mtix/data/export-pending/request-*` files temporarily add to that count. Future timestamps show age zero. Doctor warns when the oldest is more than one hour old and prints the exact safe recovery command `mtix list`. This invokes protected import-first recovery; follow any pulled-board refusal it prints, then check `mtix sync status` again. `mtix sync push` drains hub events, not this mirror work. Never delete pending files or edit database metadata, and never use `mtix sync --fix` as an unconditional retry: it discards the pulled board.

A service import lock holder retries after release; the next automatic export or either daemon tick also retries. Each trigger performs at most three successful publication passes, releasing the lock between passes; errors, contention and pulled-board refusals stop it and retain intent. Metadata errors are reported while protected publication is attempted, and unknown requests cannot be retired. Legacy requests are first migrated to durable metadata, then only captured, unchanged files are removed; crashes can temporarily leave duplicate counts and conservative oldest ages. Concurrent old clients may keep adding legacy files, so the storage bound applies to new clients after migration. A final identity check detects a legacy file replacement observed before unlink; an uncoordinated old writer can still replace it after that check. Automatic recovery never overwrites a changed, unreadable or refused pulled board. Publication files are synced; Unix directory Sync EINVAL/ENOTSUP is logged as best-effort and other directory errors remain failures. Windows does not sync directory entries, so unsupported directory Sync carries no power-loss guarantee.

## Optional committed-board reader

The upgrade service provides an optional read-only Git ancestor-board reader for an import in your own checkout. It reads the common ancestor of `ORIG_HEAD` and the configured upstream, then reads that commit's `.mtix/tasks.json`; it never changes Git refs, the index, the checkout or the local database, and never fetches or prompts. A trusted supported Git installation, self-contained ordinary repository metadata, available local history and one unambiguous base are required. Shallow repositories (`.git/shallow`) and borrowed-object repositories (`.git/objects/info/alternates`) are conservatively unavailable even when Git can read a base; this supported-layout boundary does not imply that every borrowed-object graph is incomplete. Missing history, an absent committed board, other unsupported metadata or platform policy, invalid board data and the fixed time/output limits also return an explained unavailable result. A Git-less or mgit-only repository has the same clean fallback; do not install a repository-supplied executable or change metadata to force a result.

This reader reports graph and board provenance; it does not establish lineage of an arbitrary incoming file. The upgrade import's last-exchanged-first ancestor selection and three-way loss check are separate consumer work. Existing import refusal and recovery behavior still applies: retain the refused board, follow the printed guidance, and do not overwrite it merely because Git is available.

## Received provenance

Successful automatic import and fully drained eligible hub pull record local received provenance in `.mtix/data/exchange-record.json` on supported Unix systems. Local changes, exports, pushes and partial/refused exchanges do not replace it. `mtix sync status` and the local `sync.exchange-record` doctor check report presence/source/time and omission warnings; the record is not proof of incoming lineage or that local changes reached the hub. Windows receipts remain unsupported pending native verification. A saved omission may be stale after diagnostics failed to clear. An abandoned `.exchange-record-*` temporary artifact requires an operator to stop all project writers and remove only that confirmed individual artifact; readers never promote or delete it. See USERMANUAL received-provenance recovery and EXPORT-FORMAT for the precise receipt contract.

A hub receipt is published only when the completed pull observes no pending outbound journal events, including held push events, in the same board snapshot. Pending work preserves the prior receipt (or its absence) and reports `pending-outbound`. Run `mtix sync push`, resolve any held work it reports, then run a new, complete `mtix sync pull`; push alone does not publish a receipt or clear that warning. Older hub receipts whose outbound boundary is absent or null remain readable, but status and doctor infer `outbound-boundary-unknown` without rewriting them. This is historical uncertainty, not a recorded failed exchange; a later saved omission takes precedence. A fresh receipt with known zero replaces that uncertainty only after a new eligible pull.

Receipt diagnostics use fixed categories; unknown stored or supplied values report `unknown`. A completed publication failure keeps its specific category. Unexpected, missing or repeated fetched IDs prevent a new receipt without changing valid event application. Pull requires exclusive local sync ownership; retry after a contending owner finishes.

A contended local sync lock makes ordinary `mtix sync pull` fail. With `MTIX_SYNC_HOOK=1`, native lock contention instead warns that the pull was not performed and returns success. Retry after the current owner finishes; no pull was completed or automatically retried. Filesystem acquisition failures and cancellation remain errors. Never delete the sync lock file to bypass its owner.

## Task history in tasks.json (experimental)

Each task carries a change log (field, old and new value for structured fields, actor, origin, time). By default `.mtix/tasks.json` does not include it, so every released mtix can still read the file. The switch is `history.export`:

1. **Configure.** `mtix config set history.export true` turns it on; `mtix config set history.export false` turns it off. Turn it on only when the user asks and every machine and daemon that reads or writes this board runs this version or later: mtix 0.5.4 and earlier fail the checksum of a file that carries history. `mtix config set history.export true` is refused, with the fix, while a session registration or daemon heartbeat seen in the last 30 days lacks the task-history marker that every build from 0.6.0 writes, which means an older mtix (nothing is written; version strings are not judged). `mtix doctor` (text and `--json`) adds a `history.export.guard` row once the switch is on or an older build is detected: warn with the fix while the switch is off, fail while it is on, with the blockers and `min_version` in its `data` object; run doctor until it passes. The guard cannot see other machines, CI jobs or clones that read `.mtix/tasks.json` through git (mtix 0.5.4 records no registration and the file names no writer while the switch is off), so ask the user to confirm `mtix --version` on each of them before enabling. The switch lives in the tracked `.mtix/config.yaml`, so a clone that pulls `history: export: true` writes 2.1.0 without having run this guard: run `mtix doctor` in every clone after pulling the line; the `history.export.guard` row fails there when an older build is seen, and the fix is `mtix config set history.export false` until that machine is upgraded.
2. **Verify.** `mtix config get history.export` shows the setting. After the next change, `.mtix/tasks.json` has `schema_version` `2.1.0` and a `history` list on the tasks that have entries; with the switch off it stays `2.0.0` with no history keys.
3. **Use.** History of tasks that no longer exist travels in an optional top-level `history` list, covered by the checksum. `mtix import` (replace or merge) and the automatic import union the file's history into the store by entry id: a local entry is never dropped or changed, an entry the store already holds is counted as skipped, and the union is idempotent, so importing the same file twice adds nothing. The import result (`--json`) carries `history_added`, `history_skipped`, `history_conflicts` and `history_skipped_legacy_key`. A conflict is an entry id the store holds with other content: the local entry is kept, the import still succeeds and a warning names the count and the first few entry ids, never the content. Entries keyed by an old dot id rather than a task uid are skipped and counted, because the dot id could name a different task on another machine. The automatic import reports conflicts and skipped legacy-key entries once per imported file on stderr (with `--json`: one JSON line with `"warning":"history_import"` and the counts). An entry id the file repeats with different content is stored in neither copy and counts as a conflict. The older-writer warning applies only while `history.export` is on: when the file's last writer is older than the first mtix release that keeps task history (0.6.0 today; the threshold rises whenever the history format changes in a way older writers would lose) or recorded no version, the import prints the warning "history may be incomplete: board last written by mtix X; upgrade mtix on that machine" (for a file with no recorded version: "...written by mtix of an unrecorded version; upgrade mtix on that machine") on stderr, prefixed `warning:` for `mtix import` and `mtix: warning:` for the automatic import (with `--json`: a `warnings` list in the result, and a one-line JSON `{"warning":"history_incomplete",...}` on stderr for the automatic import). A writer at or above that release, a development build and a board with `history.export` off never warn. Upgrade that machine and let it write the board again; do not hand-edit entries.
4. **Troubleshoot.** An older mtix reporting `checksum verification failed` on a file with `schema_version` `2.1.0` is not corruption: that binary cannot read history (mtix 0.5.4 exits 1 with `import failed: checksum verification failed: invalid input` and stores nothing). The minimum version is 0.6.0: upgrade it, or turn the switch off and let the next change rewrite the file as 2.0.0.
5. **Recover.** `mtix config set history.export false`, then run any writing command (for example `mtix sync push`) so the file is rewritten without history. The local change log is kept in the store either way. `mtix recover` keeps it too: every valid entry the damaged store still yields goes into the recovered file, which is then export format 2.1.0 whatever the switch says (the file is private and gitignored), and `mtix import --mode replace` of that file in a fresh project puts the entries back (it asks for the typed ticket count at a terminal when the store holds tickets, so it cannot run unattended); the next write of `.mtix/tasks.json` follows the switch again. Entries that fail validation are dropped, each batch reported in a recover note (`task history entries were dropped as malformed`), and the import skips an entry keyed by a legacy dot id instead of a task uid (counted in `history_skipped_legacy_key`).
6. **Bound it (optional).** `mtix config set history.max_entries_per_task <N>` keeps at most N change entries per task; unset (the default) keeps everything. Only a positive whole number is accepted, and `mtix config set history.max_entries_per_task ""` unsets it. When a task's change entries exceed N, the next change to it trims the oldest down to 90% of N (at least one is kept) and records one `retention_drop` marker (field `retention`, the count dropped in `new`, the cutoff time of the newest dropped entry in `old`); markers and redactions are never trimmed. Lowering the limit trims only at the next change, never in a sweep. A long-running process (daemon, MCP server) reads the limit when it starts, so restart it after changing the limit. An import or sync skips an incoming change entry at or before the cutoff this copy of the board recorded when it trimmed the task (a local record that is never exported, imported or synced), so trimmed entries do not come back (counted as `history_skipped`). The cutoff is local to each copy: trimming on one machine does not trim the others, and a copy that never trimmed keeps every entry. An incoming entry dated more than 24 hours ahead of this machine's clock is skipped and counted (a wrong clock must not erase local history), and a cutoff is never later than this machine's clock: a change entry dated ahead of the clock (inside the 24 hour allowance) is neither counted toward the limit nor trimmed until the clock passes it (`mtix doctor` reports how many in `ahead_of_clock`). A cutoff recorded while the clock ran ahead and now later than the clock counts as the clock on import (entries trimmed meanwhile may return from a peer); doctor warns and shows the fix, counting these in `cutoffs_ahead_of_clock`. A marker received from another machine is stored as history but is never a cutoff, and a marker with an unreadable cutoff or count is skipped with a warning. `mtix doctor --json` shows the `history.size` row with rows, tasks, `largest_tasks`, `max_entries_per_task`, `oversize_tasks` and `ahead_of_clock` in its `data` object (the row appears once the board has history or a limit is set; it warns, naming the key and the exact `mtix config set` fix, when a hand-edited value is not a positive whole number, because such a value is read as unset and nothing is trimmed). `mtix show <id> --history` lists a task's history newest first (`--history-limit`, default 50); `mtix show <id> --json` carries the same list as `history`, an empty list when the task has none (each entry has `id`, `task_uid`, `ts`, `actor`, `origin`, `kind`, `field`, `old`, `new`). Free-text fields show no text.

Never edit history entries in `.mtix/tasks.json` by hand (the checksum covers them), and never turn the switch on to work around a sync problem.

### Removing sensitive text (0.6.0)

These steps clean an editable current field and a fresh snapshot, not every
retained copy. Coordinate with the team, pause other writers and syncing, and
resolve any pending auto-import refusal before replacing the board file. Never
paste secrets into tasks, comments or activity notes, and never print credentials
while checking cleanup.

1. Replace the affected editable field with a clean value. For example,
   `mtix update PROJ-1 --description Clean` replaces the description; use the
   appropriate flag for the affected field and replace `PROJ-1` with its task id.
   This does not change other fields, comments or activity records. Free-text
   task-history entries omit old and new text; structured fields retain values.
   Overwriting labels or assignee leaves the old value in local history and,
   while `history.export` is on, in exported history.
2. `history.export` is `false` by default. If it was on, turn it off with
   `mtix config set history.export false`, then verify `false` with
   `mtix config get history.export`. This excludes history from a fresh export,
   not the current fields, comments or activity that the export also carries.
3. Re-export from the project root to a new private file, then replace
   `.mtix/tasks.json` only if export succeeds. In a POSIX shell:

   ```sh
   (umask 077; set -C; mtix export --board-only > .mtix/tasks-clean.json) &&
     mv .mtix/tasks-clean.json .mtix/tasks.json
   ```

   The temporary name must not already exist; the command refuses to overwrite
   it. On failure, keep the original board file and do not publish the partial
   export. On success, the fresh snapshot has no per-task or top-level history and no inbox journal.
   Do not hand-edit history or its checksum, and do not import an edited snapshot
   expecting it to erase local entries: history import keeps local entries.

The local SQLite store keeps task history even with export off. In 0.6.0, no
supported command selectively removes a task-history entry. Retention can trim
old ordinary change entries, but it is not targeted erasure and does not clean
other copies.

Sync sends task creation and field-change payloads, including free text,
separately from the history export. Older queued events can still carry sensitive
text after the current field is cleaned. mtix 0.6.0 cannot erase retained hub
copies. Coordinate those copies and queued events with the operator before
resuming sync; a clean snapshot or field does not purge them.

Past Git history, other clones, copied exports and backups are outside mtix's
reach. A new clean commit leaves past commits intact. Removing sensitive text
from past commits requires a Git history rewrite and a team-coordinated
force-push; every existing clone must re-clone from the rewritten repository.
Do not push old history back. Re-cloning does not erase hub copies. Task-history
redaction is planned for the protocol-2 release; it is not available in 0.6.0.

## Requirements checklist

Before setup, confirm each item with the user or the database administrator:

- **PostgreSQL 15 or later.** mtix's own tests run against 16 and 17. Roles and grants below are written for 15 and later.
- **TLS with `sslmode=verify-full`.** mtix refuses weaker modes for any host that is not loopback. If the server certificate does not chain to a publicly trusted CA, you need that CA bundle (see the connection notes below).
- **Reachability.** Either a public TLS endpoint or a private network path from every machine that syncs (a VPN or private network counts).
- **A direct or session-mode connection**, not a transaction-mode pooler.
- **Two database roles**: a table owner for setup and administration, and a least-privilege writer for daily sync (next section).
- **`pg_dump` on `PATH`** on the machine that runs `mtix sync backup`.

## Connection notes

mtix connects over TLS with `sslmode=verify-full` and needs a **session-mode**
connection for the migration path. Match your platform to the capabilities
below; each one maps to one mtix setting.

- **Connection pooling.** If your provider offers connection pooling, use its
  **direct** endpoint or its **session-mode** pooler (usually port 5432), never
  the transaction-mode pooler. Transaction mode breaks the session semantics
  the migration single-flight relies on.
- **Certificate authority.** If the server certificate does not chain to a
  publicly trusted CA (a private CA), `verify-full` needs that CA bundle: obtain
  it from your provider's console or your DBA, then set
  `MTIX_SYNC_SSLROOTCERT=/path/to/ca-bundle.crt` (or add `sslrootcert=` to the
  DSN). If you skip it, mtix's error names the setting. A publicly trusted
  certificate needs no extra setting.
- **Database that pauses when idle.** If the database scales to zero or
  suspends after inactivity, the first command waits for it to resume, and a
  direct endpoint may refuse the first connection while it is suspended. Wake
  it once (run any trivial query) before `mtix sync init`, or keep it active
  during setup. mtix does not poll the hub on a timer from the CLI, and the daemon
  contacts it only after activity by default (`sync.hub_contact`), so an idle
  database stays idle unless you set an interval (a waiting session's
  listener, `sync.listen`, keeps the hub contacted while it waits; `sync.listen off` stops that).
- **Tables exposed over an HTTP API.** If your platform can expose tables
  through an HTTP API, keep the mtix tables unexposed. `mtix sync doctor`
  confirms reachability and schema; it does not check exposure, so verify that
  in the database platform's own settings.
- **Any provider.** `statement_timeout` is applied per connection via SQL (not a
  startup parameter), so it is honored even behind proxies and poolers that
  drop startup parameters. `sslmode=require` is rejected for non-loopback
  hosts; use `verify-full`, with `MTIX_SYNC_SSLROOTCERT` if the server uses a
  private CA.

```bash
export MTIX_SYNC_SSLROOTCERT="/path/to/ca-bundle.crt"   # only for a private CA
export MTIX_SYNC_DSN="postgresql://<user>:<pw>@<host>:5432/<db>?sslmode=verify-full"
```

- **Special characters in the password.** The URL form needs a password with
  `/`, `?`, `#`, `%` or a space percent-encoded. To avoid encoding, give the
  DSN in the libpq key=value form and single-quote the password, escaping `'`
  and `\` with a backslash. Or leave the password out of the DSN and set
  `MTIX_SYNC_PASSWORD`; a password in the DSN takes precedence. The TLS rules
  are the same for both forms.

```bash
# Shell single quotes pass the DSN through unchanged. This form suits a password
# with no space, quote or backslash in it; for any other password use the second form:
export MTIX_SYNC_DSN='host=<host> port=5432 dbname=<db> user=<user> password=<pw> sslmode=verify-full'
# Or keep the password out of the DSN and read it without echo, so the shell
# never expands $, backticks or backslashes in it:
export MTIX_SYNC_DSN='postgresql://<user>@<host>:5432/<db>?sslmode=verify-full'
IFS= read -r -s MTIX_SYNC_PASSWORD && export MTIX_SYNC_PASSWORD
```
Do not put a generated password inside shell double quotes: the shell rewrites
`\`, `$` and backticks in it before mtix sees it.

## Least-privilege roles

Two roles keep the daily credential small. **The owner** creates and owns the sync tables, so it runs `mtix sync init`, `mtix sync repair-uids`, `mtix sync mark-restored`, `mtix sync harden` and `mtix sync migrate --yes`. **The writer** is the role every agent uses for `mtix sync push`, `pull`, `clone`, `status` and `doctor`; it cannot create, alter, drop or truncate anything.

The database administrator runs these statements, never an agent. Passwords are set at the administrator's own `psql` prompt (`\password mtix_owner`, then `\password mtix_writer`), so no password appears in a statement, a log or a conversation. Run as a superuser or the database's owner:

```sql
CREATE ROLE mtix_owner LOGIN;
CREATE ROLE mtix_writer LOGIN;
CREATE DATABASE mtix_hub OWNER mtix_owner;
\c mtix_hub
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
GRANT USAGE, CREATE ON SCHEMA public TO mtix_owner;
GRANT CONNECT ON DATABASE mtix_hub TO mtix_writer;
```

After the owner has run `mtix sync init` once (setup step 3), the owner grants the writer its privileges. A role that syncs without owning the sync tables needs exactly this list:

- USAGE on the schema;
- SELECT on `sync_events`, `sync_hub_state`, `sync_node_collisions` and `sync_project_clients`;
- INSERT on `sync_events`, `sync_conflicts` and `sync_project_clients`;
- UPDATE on `sync_project_clients`;
- USAGE on the sequence `sync_conflicts_conflict_id_seq`;
- EXECUTE on the function `record_restore_collision`;
- UPDATE on `sync_node_collisions`, only for a role that runs `mtix sync collisions resolve`;
- SELECT on `node_renumber_remaps`, only for a role that runs `mtix sync migrate` on a hub without a valid node-number registry index;
- INSERT on `node_renumber_remaps`, only for a role that runs `mtix sync migrate --yes` on a hub without a valid node-number registry index.

As statements, run by the owner (replace `public` if the hub lives in another schema):

```sql
GRANT USAGE ON SCHEMA public TO mtix_writer;
GRANT SELECT ON TABLE sync_events, sync_hub_state, sync_node_collisions, sync_project_clients TO mtix_writer;
GRANT INSERT ON TABLE sync_events, sync_conflicts, sync_project_clients TO mtix_writer;
GRANT UPDATE ON TABLE sync_project_clients TO mtix_writer;
GRANT USAGE ON SEQUENCE sync_conflicts_conflict_id_seq TO mtix_writer;
GRANT EXECUTE ON FUNCTION record_restore_collision TO mtix_writer;
```

A pull also records this client on the hub. Right after `mtix sync pull` (and each daemon pull) connects, and before it reads any events, it writes one row to `sync_project_clients`: the board's sync project prefix (set by `mtix sync init`), this machine's hash and the CLI version. That one statement uses the connection the pull already opened, so it adds no connection and no timer and wakes a hub only when a pull was going to contact it anyway. It is what lets the version gate and any stale-client report see a client that only pulls. A role that only pulls therefore needs the same INSERT and UPDATE on `sync_project_clients` as a role that pushes. If the write fails, for instance for a role without those grants, the pull still completes with the same exit status, result and cursor, and prints one `WARN: pull client registration skipped` line that names the grant; the client then stays invisible to the version gate. To verify, after a pull the owner finds the client in `SELECT project_prefix, cli_version, last_seen_at FROM sync_project_clients ORDER BY last_seen_at DESC;`, or checks the role with `SELECT has_table_privilege('ROLE', 'sync_project_clients', 'INSERT') AND has_table_privilege('ROLE', 'sync_project_clients', 'UPDATE');`, which must return true (replace `ROLE` with the pulling role's name).

Three more grants are for a writer that also runs the command named in the comment; leave them out otherwise:

```sql
GRANT UPDATE ON TABLE sync_node_collisions TO mtix_writer; -- only for a role that runs `mtix sync collisions resolve`
GRANT SELECT ON TABLE node_renumber_remaps TO mtix_writer; -- only for a role that runs `mtix sync migrate` on a hub without a valid node-number registry index
GRANT INSERT ON TABLE node_renumber_remaps TO mtix_writer; -- only for a role that runs `mtix sync migrate --yes` on a hub without a valid node-number registry index
```

The writer holds no UPDATE on `sync_hub_state`, so it cannot run `mtix sync mark-restored`, and no INSERT on `sync_node_collisions`: the hub function `record_restore_collision` records restore collisions as the table owner. A writer that runs `mtix sync backup` also needs SELECT on every sync table and sequence; run the backup as the owner instead.

`mtix sync doctor` checks the writer's privileges and prints the exact GRANT or REVOKE for each gap. To restrict who else can use the sync tables, the owner runs `mtix sync harden`, a dry run that lists every role it would change; the admin skill has the details. Never pass `--apply` until the user has approved the dry run's role list.

## Credentials

The hub connection string (DSN) comes from one of two places, in this order:

1. the `MTIX_SYNC_DSN` environment variable of the process that runs mtix;
2. the `.mtix/secrets` file, mode 0600, holding the DSN and nothing else. `mtix sync init` adds it to `.gitignore`; `mtix sync doctor` fails its `secrets file mode` check if the mode is looser.

mtix refuses a DSN found in any tracked config file, and it accepts no DSN on the command line. A DSN looks like `postgresql://<user>:<password>@<host>:5432/<database>?sslmode=verify-full`.

**You never read, print, paste, echo, log or commit the DSN or a password.** Ask the user to set the environment variable in the shell or service that launches the agent, or to create `.mtix/secrets` themselves. Do not run `cat .mtix/secrets` or `env`, and never put a credential in a ticket, a comment, a commit or chat. If a credential has leaked, tell the user to rotate it at the database.

Use the writer's DSN for daily sync. The owner's DSN is for the commands in the owner list above, which the user runs or which you run only while the user has pointed `MTIX_SYNC_DSN` at the owner for that one command.

## Set up a hub from zero

1. Confirm the requirements checklist, then ask the database administrator to create the database and both roles with the statements above.
2. Ask the user to put the **owner's** DSN in `MTIX_SYNC_DSN` for this step.
3. Run `mtix sync init`. It runs the schema migration under a lock and creates the sync tables, functions and triggers. If it reports divergent history because this project already holds tasks the hub does not know, stop and ask the user: the way out is `mtix sync reconcile`. Its `--discard-local` path deletes local tasks and unpushed changes, needs `mtix sync push` and `pending` 0 first, and needs the ticket count typed at an interactive terminal, so the user runs it.
4. Ask the administrator to run the writer's GRANT statements from the previous section, then ask the user to switch `MTIX_SYNC_DSN` (or `.mtix/secrets`) to the **writer's** DSN.
5. Run `mtix sync doctor` and fix every FAIL it reports (see "Verify with doctor").
6. Run `mtix sync push`, then `mtix sync pull`. A second machine runs `mtix init` for the same project prefix, receives the writer's DSN the same way, and runs `mtix sync clone` to rebuild the local store from the hub.
7. Run `mtix docs generate` in a process that can see the DSN source (`MTIX_SYNC_DSN` set, or `.mtix/secrets` present); without one, the SYNC section stays the one-line pointer. This fully refreshes the root `MTIX.md` briefing, replacing edits to that mtix-owned file. Native root `CLAUDE.md` and `AGENTS.md` get only one pointer; valid old mtix marker blocks are migrated without changing other user bytes, and malformed pairs are refused. `HYPERSWE.md` suppresses new pointers and native-file creation; existing pointers remain. Git exclusion is reconciled from all existing root pointer files on every run: all ignored adds one marked mtix block in `info/exclude`; tracked/default or no pointers removes only that owned block, preserving user rules. A user rule still ignoring `MTIX.md` with a tracked pointer produces a notice. Reference files in `.mtix/docs/` retain their existing regeneration policy: `--force` refreshes marked sections of template-based files and appends missing blocks, or rewrites a marker-free template file whole. Ask the user first if they edited a reference file that will be rewritten.

For a development hub on this machine (loopback or a local socket only), `--insecure-tls` on the sync commands allows a weaker `sslmode`; never use it for a remote hub.

## Init locking and deadlines

`mtix sync init` allows 30 seconds to connect,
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

## Daily routine

- At session start run `mtix sync push`, then `mtix sync pull`. Push first, so a pull never runs while local changes are unpushed.
- After you change tasks, run `mtix sync push`.
- `mtix sync status` shows the local queue (`pending`, quarantined and held events, open conflicts), the quarantined events refused for an invalid node id and the local tasks with such an id, and does not contact the hub.
- In a git hook or script, set `MTIX_SYNC_HOOK=1`: a transient hub error then prints a warning and the command continues. A busy local sync lock also warns that pull was not performed; retry after the current owner finishes.
- After a pull, read the output for `conflicts`, `quarantined` and `renumbered`. A task number can change once when two agents created the same number; re-resolve by title, as the operating guide says. A pull also moves a local task that was written with no creation in the sync log (for example before sync was set up) when the hub's task of that number arrives: your task, with its subtasks, dependencies and pending changes, takes the next free number and keeps its internal id, the hub's task takes the number, and nothing is lost or quarantined. The pull prints one line per moved task, `renumbered: <old number> -> <new number> <title>`: from then on the old number names the hub's task, so re-resolve your task by that title or its new number before you read, edit or close it. A manual pull prints the moves; a daemon pull (`mtix sync daemon`, `mtix daemon`) prints nothing and logs one line per moved task, with the old number, the new number and the uid, in the daemon's log. To find a move afterwards, run `mtix show <new number> --history` and look for the `display_path` entry whose origin is `hub`: it holds the old and the new number. A pull holds the hub's create instead of moving your task when a task under it has a creation the hub already knows (pushed or applied): that number is the same on every replica, so your task keeps it on this replica and the hub's task is not applied. The create is held in the quarantine, its reason reads `<number> is held by local task <uid>, whose subtree has a creation the hub knows`, and the pull prints the `quarantine:` line, `mtix sync quarantine list` shows it and `mtix sync doctor` reports `quarantined events`. Do not edit or delete it; list it with `mtix sync quarantine list --json`, give the user the event id, number and holder uid, and follow the `quarantined events` row of the troubleshooting table. Until it is settled, the number names your task here and the teammate's task elsewhere, so tell the user before you act on that number. A moved task stays unknown to other replicas until its creation is logged (backfill: MTIX-112.17.16.37), so changes you push for it are held there as quarantined events.

## Cost and databases that pause when idle

Every `mtix sync init`, `push`, `pull`, `clone`, `doctor`, `backup`, `harden`, `migrate`, `mark-restored` and `collisions` command contacts the hub, even when nothing is pending. A database that scales to zero or suspends when idle therefore wakes on each of them (a push or pull at session start is one wake-up), and the first contact after idle waits for it to resume (mtix allows each hub connection 30 seconds). `mtix sync status`, `mtix sync quarantine list` and `mtix sync repair --status` read only the local store. Task commands such as `mtix create` and `mtix done` write locally and do not contact the hub.

mtix does not poll the hub on a timer from the CLI. After activity, sync (session start and after changes), never in a loop. When `mtix daemon` contacts the hub is set by `sync.hub_contact` (read fresh every pass, so a change applies without a restart): `activity` (the default for new boards) contacts the hub every 5 seconds for 10 minutes after real activity, every 60 seconds until 30 minutes, then not at all, so a database that pauses when idle can pause; `interval:<duration>` (at least 1s) contacts it on that period all day and keeps such a database awake around the clock; `manual` never contacts it from the daemon. `mtix config get sync.hub_contact` shows the effective mode. Real activity is recorded operator-locally (outside the board, never synced) by: a local mutation command, an addressed `mtix comment --to`, a commit made through the MCP server, `mtix agent heartbeat` (run by a model turn or a person), the attach glue's session-start and prompt-submit. It is not recorded by reads, `mtix inbox`, any wait, or any waiter arming, re-arming or refreshing a lease (a second waiter process that re-arms after the first exits never moves the activity window or the clamp). The first message to a host that has been idle past the window waits for that host's next activity (or for the listen hold below). A board created before this key existed keeps contacting the hub at the daemon's own `--interval` until you set the key, and `mtix doctor` row `sync.hub-contact` says so and prints `mtix config set sync.hub_contact activity`. With `interval:<duration>` the daemon prints a one-time cost warning at start. Local work (pending-export recovery, relay, hook dispatch) runs on every pass and never depends on the hub.

The `mtix doctor` row `sync.hub-contact` reports the last pull outcome in text and `--json`: `data.last_contact` contains `at`, `route` (`poll` for the daemon or `pull` for an explicit command), `ok`, and failure-only `error_class`. `mtix sync doctor --json` carries the same object as `last_contact`. This operator-local record never syncs and contains no DSN or raw error. Recording and reading it adds no hub connection or polling timer. A successful explicit `mtix sync pull` or scheduled daemon pull replaces the failure; a later failed contact replaces success. A blocked exchange lock, a skipped pass, or shutdown during a pull preserves the last real outcome. The success/failure wording names the last hub contact, not the current pull: local failures before transport starts (such as unreadable secrets or quarantine retry failures) appear only in the daemon log and preserve that historical record. Daemon scheduling keeps its existing cadence. The most recently completed pull wins, even when a daemon callback finishes after a newer manual recovery.

| Last pull class | Recovery |
| --- | --- |
| `auth` | Repair the hub credential in `MTIX_SYNC_DSN`, `MTIX_SYNC_PASSWORD` or `.mtix/secrets`, then run `mtix sync pull`. |
| `refused` | Ask the hub operator to restore pull permissions, then run `mtix sync pull`. |
| `tls` | Set `sslmode=verify-full` in the configured DSN and supply `sslrootcert` for its trusted CA. If TLS settings already verify, check the DSN host against the certificate and ask the hub operator to renew the certificate or enable TLS, then run `mtix sync pull`. |
| `unreachable` | Restore network reachability to the configured hub, then run `mtix sync pull`. |
| `timeout` | Check hub availability and query load, then run `mtix sync pull`. |
| `pull_failed` | Run `mtix sync pull`, then `mtix sync doctor` to diagnose the failure. |

An unreadable contact record is an advisory in manual mode and a historical note without a hub; it fails the automatic-contact check when a hub is configured. On a hub board, the printed `mtix sync pull` fix replaces a malformed record after any operator-state directory problem is repaired. The row prints the corresponding exact fix. These explicit recovery commands can contact the hub. Hook-mode warnings remain failures and never run on to pull completion. In manual mode a historical failed pull is an advisory with the manual recovery; with no hub configured it is a historical note, not a permanent failing check or an instruction to pull from an absent hub. Old records remain readable, and an unknown failed class becomes `pull_failed`. Records from before this fix used `ok: true` for an attempt, so their apparent success is not verified until an explicit or scheduled pull refreshes it.

Listen hold: `sync.listen` is `live` or `off` (shipped default: `live`). A waiter (`mtix inbox --wait --agent X`) on a board that syncs through a hub or relay arms a lease and, when no daemon runs for the board, starts one detached `mtix daemon --listen` for it (the same binary, no extra argument, nothing secret on its command line) and prints one line saying so; if it starts nothing it prints why, for example `sync.listen` off or `sync.hub_contact` manual. Two waiters share one listener. See and end that listener with shipped commands, not by waiting: `mtix daemon status --listener` prints its pid and the live waiters (exit 0 running, 10 the lock is free and nothing runs, 12 a daemon that is not a listener (the OS service or a foreground `mtix daemon` or `mtix sync daemon`) holds the lock, 8 the lock is held by a process that could not be verified; exit 1 is an error, such as running outside a project, and never means none; add `--json` for machines), and `mtix daemon stop --listener` ends it and verifies the daemon lock is free (exit 0 stopped, 9 a live waiter started a new one: end the waiters first, 11 the listener is still running or could not be verified, 12 only a non-listener daemon holds the lock: stop it with `mtix daemon stop` or where it runs). Residual window: the identity check and the SIGTERM are two steps, so if the listener exits between them, an unrelated process that took its pid in that window would receive one SIGTERM; this is documented, not closed (a pidfd is not required). Both act only on this project's verified listener, never on a daemon service (use `mtix daemon stop` for that), and never signal a process they could not identify; if `stop` times out it sends SIGTERM only to the verified listener (never on Windows). It checks the working directory only where the OS reports it (Linux); on macOS mtix cannot check it and instead relies on the board's lock and PID file, process arguments and start time. While the hold is armed (real activity within `sync.listen_max_idle`) and `sync.listen` is `live`, a live waiter lease on this host makes the listener contact the hub every `sync.listen_interval` (default `10s`) even after the activity window closed, so an idle session can be woken by a message from another machine; `off` is strict activity-only contact. There is exactly one clamp: the hold ends `sync.listen_max_idle` (default `8h`, at most `72h`) after the last real activity, or sooner when the last lease's process is gone or `sync.listen` is set to `off`; re-arming or refreshing a lease never extends it. A live listening session therefore keeps a scale-to-zero database awake, at about 360 contacts an hour per board at the default interval, until that clamp; if the user does not want that, run `mtix config set sync.listen off`. `manual` overrides the hold. The listener exits within one local pass (about 5 seconds) after the last waiter lease ends, a lease whose waiter stopped refreshing it expires after 15 minutes so a crashed session cannot keep the hub awake, and after it exits nothing contacts the hub. A relay board has no database to wake, so its listener ingests the relay folder while a waiter lives. A waiter restarts a listener that exited early, but not while the board is idle-clamped (no respawn, no restart line, a quiet park). A listener started past the clamp, or on a board with no recorded activity, makes no hub contact and exits at once: a waiter that re-parks every few minutes costs the hub nothing until real activity (an addressed message or a local write) re-arms the hold. `mtix doctor` row `wake.listener.no-hub-listener` fails when waiters are parked with no listener on an armed hold and prints the fix `mtix daemon --listen`; past the clamp it passes as idle-clamped; it reads local state only. Automatic push of an addressed send: `sync.push_on_addressed_send` (default `true`) makes `mtix comment --to <agent>` (and the MCP `mtix_annotate` with `to`) push the board's pending events to the hub right after the comment commits, so you never run `mtix sync push` by hand to deliver a message. It pushes the board's whole pending prefix in order, so a comment never reaches the hub before the creation of the task it is on. The command returns at once and never waits on the network: the CLI starts one detached `mtix sync push` child, and the MCP server and `mtix serve` (the comment route, with `to` or an @agent token) push inside their own process. At most one push runs per board: inside one process a burst of sends shares one push, and across CLI processes the push lock serialises the children. Each send contacts the hub at most once, which is activity anyway, so it adds no idle contact and keeps no timer. A child that finds the push lock held probes it again for about 20 seconds (a local check, no hub contact) and then pushes itself, so a message that lands after a running push's last pass is not left behind; if the lock is still held it records `push_held` and the message stays pending. A child that finds nothing pending (an earlier push already sent the message) makes no hub contact. A push that ran but did not drain the queue (conflicts, or events waiting on a held creation) is recorded as `push_incomplete` with the fix `mtix sync doctor`, and each addressed-send push (the detached CLI child, MCP, or `mtix serve`) that reaches its 5 minute limit is recorded as `timeout` and releases the push lock. The MCP server and `mtix serve` read `sync.hub_contact` and `sync.push_on_addressed_send` at each send, so a later `mtix config set` applies without restarting them. It applies only to a board whose checkout resolves its own hub (a DSN from the environment or the secrets file) or has a relay configured; it is off under `sync.hub_contact` `manual`, off when the key is `false`, and never runs for a board the host only lists without enrolling. `mtix comment --to` prints `push: queued for hub push`, `deferred` or `off` with the reason, and `--json` carries `push` with `state` and `reason`; `deferred` means this process could not start a background push (for example a sandbox), so the host dispatcher or your next `mtix sync push` sends it. A failed push never loses the message: it stays pending and goes with the next push. The gRPC package has no `mtix serve` listener, so it requests no push. A relay board publishes on every addressed send even when `sync.relay.poll_interval` is `0` (that setting only stops the daemon polling); a relay that cannot open or publish is recorded as a failed send with class `relay_failed`, and the fix it prints is `mtix doctor`. The failure is recorded operator-locally (an error class only, never connection text), the next mtix command prints one warning line, and `mtix doctor` row `sync.push-on-send` fails with the fix `mtix sync push` (run it to see the cause) until a push completes (a plain `mtix sync push` clears it; a `relay_failed` record clears at the next successful relay pass); `mtix doctor --json` carries the same row. Switch it off with `mtix config set sync.push_on_addressed_send false`. Verify with `mtix doctor`: row `sync.hub-contact` shows the mode, the last activity, the last contact and whether any contact will happen; row `sync.listen` shows whether the hold is on, its route (`poll`), the interval, the idle clamp and when the current hold ends; each failing row prints the exact `mtix config set` command. `mtix doctor` reads only local state and never contacts the hub for these rows. Never start `mtix daemon` or a cron job or a short-interval hook that pulls without telling the user what it costs. `mtix sync daemon` is the deprecated alias and keeps a fixed 5 second cadence.

On relay-configured boards, `mtix doctor` (also `--json`) includes the read-only
`daemon.detached-listener` row. A running detached listener is INFO and prints
`mtix daemon stop --listener && mtix daemon status --listener` for maintenance.
End every `mtix inbox --wait` in this project first, then run the fix and expect
status exit 10: the lock is free and nothing runs. Exit 1 is an error, 12 means
a non-listener daemon holds the lock, and 8 means an unverified holder.
Stop reports but does not release waiter leases: they end with their waiters
or expire; a live waiter can restart the listener. Doctor never stops processes
or releases leases, even with `--fix`, and this row is absent without a relay.
Its JSON `data` carries `state`, `pid` and `waiters`; an inspection error is
WARN, without `data`, and prints `mtix daemon status --listener`.


Reply windows: when you need an answer, send with `mtix comment <id> "<text>" --to <agent> --await-reply=<duration>` (or the MCP `mtix_annotate` with `to` and `await_reply`; `await_reply` of `default` means the default). The duration defaults to 1h and is at most 8h (a longer value is clamped); a bare `--await-reply` takes the default, and `--await-reply 30m` also works. While the window is open this host contacts the hub every 60 seconds (the faster activity cadence still applies first) until that agent's reply has been fetched or the duration passes, so the answer arrives within about a minute even after the activity window has closed; the window is operator-local state and never syncs. The event also carries an optional `reply_by` deadline, which `mtix` 0.5.4 readers ignore. The per-project `mtix daemon` and the enrolled host dispatcher run the same reply accounting after every pull: once a pull has fetched the reply, the window closes. A host that pulls such an event from any sender for an agent registered on that host holds its own 60 second pulls until the earlier of `reply_by` and 8 hours after the fetch; an event addressed to an agent not registered on this host never holds, and neither does an event written on this machine (a send to an agent registered on the same host needs no hub contact, so it opens no reply window and holds nothing). Cost: a reply window or hold keeps a scale-to-zero database awake, at about 60 contacts an hour, for up to 8 hours, so send plain `--to` without `--await-reply` when no answer is needed, and answer (then ack) promptly so the sender's window closes. Holds chain: a newer event with a later `reply_by` holds again, so with both limits unset (the default) a sender that keeps sending keeps this host pulling every 60 seconds, and the daily cap below is the bound. Optional host-local limits, unset means unlimited: `mtix config set wake.remote_awake_daily_cap <seconds>` caps the seconds in a UTC day that other senders' deadlines may hold this host's pulls and `mtix config set wake.reply_extensions_per_hour <n>` caps the holds one sender can cause per rolling 60 minutes; `mtix config set <key> off` removes a limit. Verify with `mtix doctor`: row `sync.hub-contact` lists the reply windows open, the holds active and the remote-held seconds today (`--json` field `reply`); a window that never closes means the reply has not been fetched yet, so check `mtix inbox` and run `mtix sync pull`; an unreadable reply record is reported with its fix. `await_reply` needs an author (your agent id): a send without one is refused with an invalid-input error, and nothing is stored; a malformed window found on disk is skipped and counted in `--json` field `reply.skipped_windows`, with the fix in the row (re-send with a non-blank author and an awaited agent; the record clears itself after a day).

## Verify with doctor

Run `mtix sync doctor`, or `mtix sync doctor --json` for machine-readable output. Exit code 0 means no check failed; 2 means at least one did. Each check names its fix, and the fix names who runs it: the table owner, a role administrator, or you.

When `PG reachable` fails, `queue draining`, `schema current` and
`hub-privileges` are `SKIPPED` with a hub-unreachable reason. Restore hub
connectivity and run `mtix sync doctor` again before diagnosing the pusher.
A reachable hub still makes `queue draining` fail when eligible events
have been pending for over an hour; a schema failure alone does not skip
that queue check. Relay-only queue checks are unchanged. In
`mtix sync doctor --json`, these skipped rows have `"pass": false` and
`"skipped": true`; `skipped` is omitted on other rows. A skipped row does
not itself fail the report, but the failed `PG reachable` check still
returns exit code 2. Unified `mtix doctor` reports the skipped rows as
`INFO` (`"status": "info"` in JSON), with the same reason.

| Check | What it verifies |
|-------|------------------|
| `PG reachable` | the connection opens and answers |
| `schema current` | the hub has the current migrations, and the connecting role can run `record_restore_collision` and cannot write collision rows |
| `queue draining` | no event waits in `pending` for over an hour |
| `quarantined events` | no pulled event is held in the local quarantine |
| `held push events` | push holds no event the hub would refuse |
| `tasks peers do not hold` | push holds no edit of a task the local sync log has no creation for; FAIL names each such task with its held event count and, in the Fix, the exact commands that re-create it, and counts the held edits whose task's creation has since reached the log (a pull brought it), with the Fix `mtix sync push`; passes (with a note) once every such task is deleted here. Retired, for every task a held event names (its own event, a child created under it, an event of a task below it, or a link to or from it): a delete made here before the sync log held the task's creation is never sent, even after a pull brings the creation; while the task's latest delete predates the logged creation and it stays deleted here, the other held events on its lines are not sent; a task `mtix gc` purged before then counts as deleted first, so its held events are never sent, even after a pull brings the task back live; a delete made after the creation is logged is sent as an ordinary delete |
| `pending import refusal` | no automatic import of `.mtix/tasks.json` awaits a decision; a pending one fails with its kind, the file and the ways out |
| `valid node ids` | every local task id is inside the node id grammar (WARN, naming each task and its uid, when one is not) |
| `unique node uids` | no two tasks share a uid |
| `board matches sync log` | on a project that syncs, the board holds every task the local sync log creates |
| `secrets file mode` | `.mtix/secrets` is mode 0600 (passes when the file is absent) |
| `hub-triggers` | every hub function and trigger exists, is bound correctly and is enabled |
| `hub-privileges` | which roles besides the owner can use the sync tables |
| `no orphan applied` | every applied event has a matching task or tombstone |
| `relay configured` | the experimental file relay, only when `sync.relay.dir` is set (it also adds `relay reachable` and `relay record`) |
| `relay quarantined records` | on a board where relay ingest has ever skipped a record: FAIL while a skipped record is unresolved (the detail names the peer and relay sequence, and the Fix is the exact `mtix sync quarantine resolve` command); passes once every one is settled |

A WARN does not fail the run and blocks nothing. `hub-privileges`, `hub-triggers` and some `schema current` findings are WARN by default and FAIL only in strict mode (the `sync.keep_roles` config key is set). The goal of setup is a doctor run with no FAIL. Run doctor again after each fix.

## Troubleshooting map

| Symptom | Cause | Fix |
|---------|-------|-----|
| `sync lock` is busy and pull was not performed | another local sync owner is active | Retry after the current owner finishes. Hook mode warns and skips this pull; ordinary mode fails. Never remove the lock file to bypass ownership. |
| `mtix sync --fix` fails with `tasks.json was not rewritten because the sync lock is busy` (exit non-zero; `--json` prints `"written": false`) | another local sync owner (a push, pull, import or export) held the lock for the whole 2 second wait, so tasks.json was not rewritten and a pending export request was recorded | Wait for the other mtix command to finish, then run `mtix sync --fix` again only if you were already right to run it (it drops the file's edits); `mtix sync status` shows the pending export. The success line (`Sync fixed` or `Sentinels refreshed`, `"written": true`) appears only when the file was rewritten. Never remove the lock file to bypass its owner. |
| `PG reachable` fails, or a TLS error names `MTIX_SYNC_SSLROOTCERT` | the database is unreachable or paused; the certificate chains to a private CA; a transaction-mode pooler is in use | Retry once while a paused database resumes. For a private CA ask the user to set `MTIX_SYNC_SSLROOTCERT` to the CA bundle. Use a direct or session-mode endpoint. |
| `secrets file mode` fails | `.mtix/secrets` is looser than 0600 | Ask the user to run `chmod 600 .mtix/secrets`. |
| `schema current` names a missing migration | the owner has not run `mtix sync init` since an mtix upgrade | Ask the table owner to run `mtix sync init`. |
| `schema current` names a role that cannot execute `record_restore_collision`, or can write collision rows | the writer's grants differ from the list above | Ask the table owner to run the GRANT or REVOKE the check prints. |
| `schema current` names the node-number registry index | the index is not valid or not ready | Ask the table owner to run `mtix sync migrate --yes`, then `mtix sync init` again if init asked for it. |
| `pending` never goes down; `queue draining` fails | an earlier push delivered events whose confirmation was lost | Run `mtix sync push`: it acknowledges events already on the hub (the `already on the hub` count) and pushes the rest. |
| `quarantined events` fails | `mtix sync pull` held events it could not validate or apply | Run `mtix sync pull` again. If events remain, run `mtix sync quarantine list` and give the user the event ids and reasons. Never delete quarantine rows or raise `sync.max_lamport_jump`. Text output shows each event id double-quoted with control and non-ASCII characters escaped (for example `"0193fb00-0000-7000-8000-000000000001"`). That form is display only: never paste it into a command, and take the exact id from the `--json` output. Only rows recorded by older versions can still show an id as received in validator refusal reasons or local store error text, so always take the exact id from the `--json` output. |
| `tasks peers do not hold` fails, or push prints `held event ... no logged creation: task <id> ...` | the task is on this board but the local sync log holds no creation of it (a merge import made before the project first synced, or a task from before the sync log existed), so no peer holds it and every peer would quarantine its edits; push holds every edit of it, of the tasks below it and every link to or from it, and never sends them. Every push checks these holds again and releases the held events of a task live here once the log holds the task's creation (a `mtix sync pull` brought a teammate's creation of the same task); a delete made after that is sent as an ordinary delete; the check then says the next push sends them | If the check says the next push sends them, run `mtix sync push`. Otherwise read the check's `fix` (`mtix sync doctor --json` gives `fix`). For each task it names: `mtix show <id> --json` to read the task, `mtix create "<its title>" --under <parent> --description ... --prompt ... --acceptance ...` to make it again as a new task (then its child tasks under the new task, and its comments with `mtix comment`), then `mtix delete <id> --cascade`. Push sends the new task like any other. The held events of the deleted task, its delete included, stay held as a record and are never sent, even after a later `mtix sync pull` brings a teammate's creation of the same task, whichever held event named the task (its own, a child created under it, an event of a task below it, or a link to or from it), and the check passes with a note: this replica alone keeps the old task deleted, and a teammate's task stays live on every peer. The same holds when `mtix gc` purged the task before the sync log held its creation: its held events stay retired for good, even if a later pull brings it back here live with the teammate's content. A delete made after the pull is an ordinary delete and is sent (the latest delete decides). `mtix undelete <id>` makes the check fail again before such a pull; after the pull, an undeleted task's held events are sent and only its delete stays held. Never delete quarantine rows, and never run `mtix sync backfill --force` for this: it re-sends every task's history. A task that has its creation in the log pushes as before. |
| `held push events` fails, or a `WARN: ... over the 65536-byte sync limit` line | push holds an event the hub would refuse | Follow the fix doctor prints for each event: shorten or split the field and save it again; for a held relay-carried task creation (permanent: relay-carried tasks are never renumbered, no command in this build clears it, edits to it or its subtree and every later dependency link only add held events), do not edit it, and escalate to the operator; for any other held task creation, stop editing that task and tell the user. |
| `pending import refusal` fails | an automatic import of a changed `.mtix/tasks.json` was refused and waits for a decision, or its refusal record cannot be read | Read the check's `fix` (`mtix sync doctor --json` gives `fix`) and give the user the ways out it names; when it lists more than one, the user chooses: never run `mtix sync --fix` (drops the file's edits) or the option that deletes local tasks (it needs the typed count at a terminal) on your own. Do not edit or delete `.mtix/tasks.json` or the refusal record. For a record that cannot be read, move it aside, do not delete it; for a `.mtix/tasks.json` that cannot be read, check its permissions and path type or restore it from git, and never move or delete it. |
| `quarantined events` names an `invalid node id` | a pulled event names a task id outside the node id grammar, such as `AA-1é.4`; it is never applied | Inspect with `mtix sync quarantine list --json` and report the event ids, nodes and reasons to whoever runs the hub. No retry applies these events. After review, record a local receipt with `mtix sync quarantine acknowledge --handle <handle> --reason <text>` (the handle is in the HANDLE column of `mtix sync quarantine list` and in doctor's Fix; it works for every id, including ones with NUL or invalid UTF-8) (invalid-node-id pull/sweep events, and the orphaned dependent events a clone quarantined, reason `clone origin: orphaned dependent event`; reason up to 500 UTF-8 bytes; no terminal required). It stays retained and unapplied; doctor passes this check only when no unacknowledged pulled event remains. Doctor's Fix names the event by its handle: the first 12 hex characters of the SHA-256 of the exact event id bytes, which `mtix sync quarantine list` also prints in a HANDLE column (`handle` and `event_id_sha256` in `--json`). The handle is always printable and typeable, even when the id holds NUL, invalid UTF-8 or shell metacharacters, so the printed command can be copied as it is: `mtix sync quarantine acknowledge --handle <handle> --reason '<your explanation>'`. Replace `<your explanation>` with why this event is safe to accept as unapplied; without `--reason` the command is refused. A handle may be shortened to 8 hex characters; one that matches more than one event is refused with the length that separates them. Use the positional `<event-id>` form only for an ordinary id. Then run doctor again after each acknowledgement. Use `mtix sync quarantine list --json` to report the original id to the operator; JSON keeps NUL and escapable bytes in the id exactly but shows invalid UTF-8 bytes as U+FFFD; `event_id_sha256` and the handle always name the exact stored bytes. A printed handle may be longer than 12 characters when two retained events share a shorter prefix. See the admin invalid-node-id routine. |
| an id in output is quoted with backslash escapes, such as `"a\nb"` | ids that can come from sync (sync event ids, including the winner and loser of `mtix sync conflicts list`, task uids, annotation ids) are shown in plain text output as double-quoted printable ASCII, so control or non-ASCII characters in a stored id cannot affect a terminal or log; the stored id is unchanged; `mtix sync collisions list` shows both held and incoming task uids in full with the same quoting and escaping, without truncation; its `--json` output preserves the exact uids. The task uids that `mtix sync doctor` names in its invalid-node-id detail and that `mtix sync repair-uids` prints for a hub/local mismatch are quoted and escaped the same way in text; their `--json` output carries the exact uids. REST, MCP and gRPC do the same in text and error messages; their JSON and protobuf fields carry the exact id. Validator refusals, local store and apply-path errors, and hub push and collision errors name the event id the same way; only rows recorded by older versions, in validator refusal reasons or local store error text, can still hold the raw id. An id or text a caller sends that a server repeats in an error or result message is escaped in the message (control, invisible and invalid bytes appear as `\n`, `\r`, `\t`, `\xNN`, `\uNNNN` or `\UNNNNNNNN`; printable text stays readable; a literal backslash is not escaped, so read the escapes as a hint); the JSON fields still carry what was sent. The exact id is in the quarantine event_id column and in --json output, not in a log field or error text | Read the escapes as the id and report the quoted form; use the JSON output for the exact value. Never edit or rename a stored id. |
| `valid node ids` WARN | an earlier sync brought in a task whose id is outside the node id grammar | The task stays readable and editable here (`mtix show <uid>`), but other replicas quarantine its changes. Recreate each task you still need with `mtix create` and stop using the old one. |
| `unique node uids` fails | two tasks share a uid | Do not edit the database. Follow the recovery the check names, and ask the user. |
| `board matches sync log` fails | a replace import of an earlier version deleted tasks whose events stay in the local sync log; a pull acknowledges those events instead of applying them, so it cannot restore the tasks | Tell the user. The steps the check prints rebuild the board from the hub, run one at a time: `mtix sync push`, check that `mtix sync status` shows `pending` 0, then `mtix sync reconcile --discard-local --yes`, then `mtix sync pull`. The discard deletes every local task and unpushed change, which is why `pending` 0 comes first; it asks for the ticket count typed at an interactive terminal, so the user runs it. |
| `mtix import --mode replace` fails with `this store syncs with a hub` | a replace would delete tasks and changes whose events stay in the local sync log, and a pull could not restore them; the replace needs the ticket count typed at an interactive terminal, so an agent never runs it | Run `mtix sync pull` to receive teammates' changes. To rebuild the board from the hub, ask the user to run the commands the refusal names. A replace into an empty store, such as a restore into a fresh data directory, still runs. On a project that never synced a replace is allowed and discards the pending events of the tasks it drops, so a later first push cannot create them; a project that published to or ingested from a file relay counts as synced, and the automatic import records a configured relay or hub as the hub-connected mark before it imports, so a project with a relay configured is refused too. While an exported `MTIX_SYNC_DSN` is set, or a DSN key sits in a tracked config file, or the secrets file has the wrong mode and is empty, `mtix import --mode replace` is refused, and so is an automatic replace that would delete local data or drop a task the sync log holds (one that deletes nothing still runs). None of these is recorded, so removing it lifts the refusal. A secrets file that holds a DSN is recorded as the hub-connected mark by its content, whatever its mode, so fixing the mode does not lift the refusal. If the hub evidence cannot be read (for example `.mtix/secrets` is not a regular file), the automatic import stops and the replace refuses, naming the cause: fix the file, then retry. |
| `hub-triggers` WARN or FAIL | a hub function or trigger is missing, rebound or disabled | Ask the table owner to run `mtix sync init` or the `ALTER TABLE ... ENABLE TRIGGER` statement the check prints. |
| `hub-privileges` WARN | roles besides the owner can use the sync tables | Acceptable on a private network. To restrict, the owner runs `mtix sync harden` (dry run) and, with the user's approval of its role list, `--apply`. |
| `mtix sync conflicts list` shows conflicts | two machines changed the same field | `mtix sync conflicts resolve <id>` records a decision and changes no task: apply the chosen value with `mtix update`, then push. |
| `mtix sync status` counts unresolved conflicts after upgrading from 0.5.3 or earlier, although only one machine ever wrote | before 0.5.4 a pull replayed this store's own pushed events and logged them as lww conflicts; both events of such a row were emitted by this store | Nothing to run: such rows are not counted, and the count clears by itself on upgrade, with no write to the store. `mtix sync conflicts list --all` shows them as `self_replay=true`, and `mtix sync doctor` reports their number in its `self-replay conflict rows` check (always PASS, fix: none required). Do not resolve one: it is refused. A conflict with an event from another machine, or with an event this store no longer holds, is still counted. |
| a task is blocked on a restore collision | the hub was restored and two settled tasks claim one number | `mtix sync collisions list` shows them; ask the user, who resolves with `mtix sync collisions resolve`. |
| a task is `in_progress` again after `mtix done`, with `closed_at` still set | own-event replay, below | `mtix sync repair --status`, below. |

**Own-event replay.** Before 0.5.4 a pull could re-apply events this machine had already pushed, in the order they arrived, which left a task in an older workflow state: claim, push, `mtix done`, pull, and the task was `in_progress` again. Upgrading stops new damage; it does not change tasks already reverted. Now pull no longer re-applies this client's own events: an event is this client's own when its row is in the local `sync_events` log, and pull acknowledges it instead of applying it. A task already reverted is healed by `mtix sync repair --status`.

## Recover

On a store holding restored mail, do not use `mtix sync reconcile --discard-local`: it is refused, including its dry run; typed confirmation cannot bypass this guard. Pending 0 does not mean that mail reached the hub. Keep the original store. To obtain the hub board, run `mtix init PREFIX` in a new empty directory, configure the same hub credentials via `MTIX_SYNC_DSN`, then run `mtix sync clone`. In an operator terminal, read the restored mail in the original store with `mtix inbox --include-held --agent AGENT`; hub contact can hold mail for an unregistered recipient.

Inbox salvage checks each rowid seek against a full point read and combines it with readable sequential-scan rows, continuing after a bad column. Recovery skips zero-byte and one-byte databases before any SQLite open; it does not salvage the WAL alone. The WAL may hold the only copy of committed records. Store-opening commands refuse an empty, one-byte or missing database beside a nonempty WAL, even when open-time integrity checks are bypassed. Use `mtix recover`; SQLite treats such a file as empty and deletes its WAL when it opens it, which is why it is skipped. To restore into this project, move the database and its `-wal` and `-shm` together out of the project (or move the entire `data/` directory); a copy leaves the refused files in place, so restoring here stays refused, and a copy is enough only for restoring into a fresh project. Never move only the database. Mirror and supplied private-export fallback remains incomplete. A changed or unverifiable database size after salvage also makes completeness unproven and discards acknowledgment coverage. Before opening the database, recovery verifies the WAL header, frame salts, frame boundaries and rolling checksums. An unverifiable WAL tail, even a stale tail left by normal reuse, makes recovery partial: committed records (including tickets and mail) may be missing, the lost count is unknown, and already-read mail may return unread. Keep the database and its `-wal` file together. It also runs a read-only `PRAGMA integrity_check`, with a five-second deadline observed between rows and at most 20 reported problems; a long first step can exceed the deadline. Damage, duplicate identities, conflicting copies, disagreement between reads, or an unfinished check makes the report incomplete, with loss unknown where it cannot be counted. Acknowledgement coverage is retained only when the integrity check finishes successfully and no part of inbox recovery is incomplete. Any detected damage, unavailable or unfinished check, or other incomplete result discards all recovered acknowledgement coverage, including coverage supplied by a private export. Every recovered event is then exported as unread; the report gives that count. A damaged store, or a store too large or slow for the five-second check, can therefore deliver already-read mail again: repeated wakes are preferable to hidden unread mail. An unfinished five-second check does not prove the store is damaged: acknowledgement coverage could not be proven. If the store opens, use `mtix export` to preserve readable acknowledgement coverage instead of salvage. A complete report means these checks found no damage. A `-wal` file that is absent, emptied, or shortened exactly on a frame boundary (including a header-only log) cannot be distinguished from a shorter healthy log; committed records may be missing even under a complete report. A bit flip in body text inside `sync_events.payload` or a value in `agent_inbox_cursor.cursor` can still leave a structurally valid store and pass the check; without a checksum for those fields, recovery cannot detect the changed text or a raised cursor that hides unread mail. On stores last written by 0.5.4 or earlier that lack `idx_sync_events_comment_addressee`, a change to the recipient `$.to` in `sync_events.payload` can also pass the check, redirect mail or apply another recipient’s cursor; recovery opens read-only and does not add the missing index. Keep independent private exports. It probes past damaged ranges, with at most 10,000 failed rowid probes. An unreadable upper bound or an exhausted probe budget produces an explicitly incomplete report naming the limit and rowid reached; lost records are reported as unknown or an upper bound in positions, never as an exact record count. Keep the source database and any private export. Recovery adds `.mtix/recovered-*.json` to the existing project `.gitignore` before writing; if it cannot protect the file, it writes no recovered export.

- **Reverted workflow state.** Run `mtix sync pull`, then `mtix sync repair --status` (a dry run that reads and writes only the local store). It lists each task whose state differs from this machine's event log, with the winning event, its time and which machine made it. Pull again just before `--apply`: a repair on a stale log can revert a teammate's newer change on every machine. Ask the user to review the list before you run `mtix sync repair --status --apply`; it writes a verified backup first. Never add `--force`; it also repairs tasks flagged "not a replay; review". Then run `mtix sync push`.
- **A local store that is lost or damaged.** Back up what remains, make a fresh project directory with `mtix init`, and run `mtix sync clone` there. Clone refuses while the hub holds an event that fails the pull checks, and names it; on the fresh store the recovery is `mtix sync pull`, which quarantines that event. A hub event for a task the clone never creates (an old-number leftover) is quarantined by the clone itself, which prints the count; doctor names them and prints the acknowledge command.
- **Local changes the hub never received.** Run `mtix sync push` first and check that `mtix sync status` shows `pending` 0. Never discard local state while anything is pending.
- **The hub itself.** `mtix sync backup --output <new file>` writes a portable SQL dump of every hub table with `pg_dump`. It never overwrites a file, so choose a new path each time. A restore needs the owner: the admin skill has the runbook (restore, `mtix sync init`, a passing `hub-triggers` check, then `mtix sync mark-restored` exactly once). A dump holds no privileges, so grant the writer the list above again afterwards and run `mtix sync doctor` with the writer's DSN.

## Import on a project that syncs

A merge import writes no sync journal, so on a store that syncs with a hub or relay a later hub edit to a merged value would silently overwrite it. `mtix import --mode merge` is therefore refused there, before anything is written (`import failed: this store syncs with a hub, and a merge import writes no sync journal ...`), and there is no flag that skips the refusal.

1. For a refused merge import, run `mtix sync pull` to take the hub's board.
2. To load a file anyway, import it into a new project that does not sync: make a new directory, run `mtix init` there (configure no hub), then `mtix import <file> --mode merge`. A copy of the project directory carries the sync mark and the hub config, so it still refuses. Then make the edits again in this project with mtix commands, which are journaled.
3. The automatic import of a changed `.mtix/tasks.json` follows the same rule: a file that changes a task this store holds, or adds a dependency with an end this store holds, is refused (`mtix: auto-import of .mtix/tasks.json refused: the file changes ...`; `mtix sync` shows kind `merge_synced`). Run `mtix sync --fix` to keep the local store and rewrite the file from it: that is the step that ends the refusal. Before it rewrites the file, it keeps a copy of the `.mtix/tasks.json` on disk, when it differs from the last export, at `.mtix/data/refused-boards/tasks-<UTC time>.json` (a name already taken is never replaced) and prints the path; re-make the file's edits from that copy with mtix commands, which are journaled. To take the hub's board as well, run `mtix sync pull` first and then `mtix sync --fix`; a pull alone leaves the file refused (it then reads as a conflict). A file that only adds tasks, and links between them, still imports, but the import writes no sync event for them, so they stay local only unless their author pushed them to the hub. The import prints a notice saying so (`the tasks this import added (...) wrote no sync event and stay local only unless their author pushed them to the hub`), and `mtix sync doctor` reports a refusal that still awaits a decision as its `pending import refusal` check: the detail names the kind and the file, `fix` names the ways out (also in `--json`): where it lists more than one, give them to the user and let the user choose, because `mtix sync --fix` drops the file's edits and the option that deletes local tasks needs the typed count at a terminal; the check passes when none is pending, and fails with the read error when the refusal record cannot be read.
4. Verify with `mtix sync`: `Last auto-import refusal` no longer reads `pending`.

## Same-second siblings after an upgrade (merge import)

A decompose creates sibling tasks in one second, and each clone that upgraded from before uids were shared backfilled its own uids. Two clones holding the same batch then carry different uids under the same ids, and `mtix import --mode merge` (and the automatic import after a pull) adopts the file's uid for each task. A merge lists each one under `uids adopted from the file`; the automatic import after a pull accepts the board and prints one line per task whose uid it takes at an equal creation instant with an equal title (`mtix: <id> took the board's uid in a same-second legacy adoption: ...`), after its `mtix: imported the changed .mtix/tasks.json` line.

1. **Same ids and titles (the common case).** Nothing to do: every uid is adopted, one warning line each (the merge's `uids adopted from the file` entry, the automatic import's `same-second legacy adoption` line), with nothing renumbered, duplicated or refused.
2. **Another title under the same id, for two or more tasks of one parent and one creation second.** The clones may have numbered the siblings differently, so adopting would overwrite one task with another. A merge without `--confirm` writes nothing and exits with `import requires confirmation`, naming each pair with both titles (`PROJ-5.2 (local "...", file "...")`), and naming the local renumbers too when the merge would also renumber a task; the automatic import's refusal marks the same tasks with `created in the same second as another task the file holds under another uid`. Show the pairs to the user. To keep a local task, copy it first: `mtix show <id>`, then `mtix create` with its title and description (writes stay local while the refusal is pending). Then rerun `mtix import .mtix/tasks.json --mode merge --confirm`. Do not add `--confirm` before the user has seen the pairs.
3. **Equal titles, or one task retitled alone in its second.** Adopted with a warning, as before: two swapped tasks with the same title cannot be told from the same tasks by any field, and a lone retitle is a retitle. Read the adoption lines whenever the batch repeats a title.

On a project that syncs with a hub the merge is refused as described above; take the hub's board with `mtix sync pull` instead.

## Workflow conflict history

When `mtix import .mtix/tasks.json --mode merge` refuses a workflow conflict,
read each field's local and file history before choosing `--prefer ours|theirs`
or `--ours ID,ID` / `--theirs ID,ID`. The report shows five entries per side,
newest first (entry id breaks timestamp ties), and a more count for omitted
entries. Identical shared entry records form the available common history and
are omitted; this is an identity comparison, not a wall-clock guess about
causality. When there is no shared history, every available entry is eligible.
Missing or empty history is no proof of no changes: the peer may have
`history.export` off, use an older build, or have trimmed entries. The activity
hint remains a hint; never infer the correct choice from absent history.

With `--json`, a refused workflow merge writes an object to stdout containing
`applied: false` and `workflow_conflicts`. Each field contains `local_history`,
`file_history`, `local_history_more` and `file_history_more`; text guidance
remains on stderr and the command exits with an error. History values and actor
identities are quoted in text output; JSON carries their original data.
Resolving either way keeps the union of both sides' history and adds one
value-free `resolution` record per task, even when ours leaves its values
unchanged. Its field is `resolution:<side>:<fields>`, identifying the choice and
conflicting field names without copying values. The receipt and choice commit
in one transaction. Repeating an import after the values agree adds no new
resolution receipt. Ordinary field changes are still recorded separately;
resolution records are exempt from ordinary change-entry retention. Imports reject valued or malformed resolution records before any write; the refusal names the task and entry, never the values. Ask the source writer to regenerate a valid board; do not hand-edit history or bypass its checksum.

## File relay (experimental)

A publisher killed after it appended records but before its cursor moved resumes on restart with no operator action: it checks the records past its cursor against its journal, moves the cursor over them without republishing, and refuses with `RELAY_PEER_ID_CONFLICT` when the medium is behind the cursor, when the gap, in records, is over the lower of 4096 and the publish batch limit, when the records are not a contiguous run, or when their content is not its next journal events. A failure to read the journal or to verify the records is not a conflict: it is reported with its own cause and retries on the next tick (run `mtix sync doctor` if it persists). After a publisher crash or restart leaves a torn tail in a sealed segment, the reader applies every complete record once, never a partial one, and logs `reconciled torn seal` when the next segment of the same peer and publisher epoch resumes at or before the first missing record and its first record verifies. It then continues with no operator action. A torn tail the successor does not explain, and any damage inside a sealed segment, still stalls that peer with `RELAY_SEGMENT_CORRUPT` (it is never skipped).

The relay is a second sync transport that carries the same events through a shared directory instead of a Postgres hub. It is **experimental and opt-in**: supported for trial use, its behavior and on-disk format may change in 0.6.0, and it is not yet covered by the release gate. Nothing changes for a project unless `sync.relay.dir` is set. Each machine keeps its own local `.mtix`; the directory carries events, never the database.

**Hub contact and cost.** No `mtix sync relay` command connects to a hub, and a relay-only checkout never wakes a database that pauses when idle. A peer that has both a relay and a hub configured bridges the two, and its hub contact is still governed only by `sync.hub_contact`; the relay pass itself runs on the local store and the shared directory.

**Provisional mode (relay-attached stores).** While `sync.relay.dir` is set, every child task this peer creates gets a provisional id (a uid-shaped segment such as `PROJ-1.u7c3e9a41b0d2`), never a clean number, so two relay peers adding a child under the same parent cannot collide. A task published to or ingested from the relay is never settled or renumbered. Root tasks are numbered by a hub: on a peer with a relay and no hub, `mtix create` for a root is refused with "root tasks need a hub". Do not retry it. Create the root on a hub-connected peer and let it reach this peer through the relay (`mtix sync relay tick`). A peer with both a relay and a hub may create roots; a hub-only store keeps clean numbers. Never put a provisional id in a commit or pull request. Verify with `mtix doctor` (or `mtix sync doctor`, also `--json`): the row `relay provisional mode` shows this mode and, with no hub, the root rule. It needs no configuration beyond `sync.relay.dir`, so there is nothing to fix; to leave provisional mode, `mtix config set sync.relay.dir ""` only when the user asks to stop using the relay.

On a gateway, the next hub push sends newly ingested relay events with their original IDs. If a push fails, retry it. The hub accepts each event once. Events the gateway pulled from the hub can travel over the relay without being queued back to the hub. A relay peer that took a task number the gateway already holds is refused at ingest and kept in the relay quarantine (settle it with `mtix sync quarantine resolve`, as the troubleshooting table's relay quarantine row says), never queued for the hub. If the hub later holds the number of a relay-carried task (one ingested from a relay peer, or already published by this peer) for another task, the creation is held, not renumbered, because the relay cannot move its author to the hub's number: `mtix sync doctor` fails `held push events` for it. The hold is permanent (relay-carried tasks are never renumbered), and the hub's task holding that number does not reach relay-only peers while it stands. No command in this build clears it: do not edit the held task or its subtree, because pushing more edits to them only adds held events, and escalate to the operator. `mtix sync doctor` prints this, also under `--json`. A matching hub copy of a relay event retires its forward, also when a quarantined pull is retried.

**Configure** (only when the user asks for a relay; use a directory every peer can see):

1. First peer: `mtix sync relay init <dir>`, then `mtix config set sync.relay.dir <dir>`. The store needs at least one task first. `init` creates an authenticated relay and a key under `.mtix/relay/keys/<epoch>` (mode 0600). `--no-auth` creates an unauthenticated relay and is a security trade-off: only on the user's say-so. Every peer must then set `sync.relay.require_auth=false`, and `relay privacy` keeps failing in doctor.
2. An existing peer with matching local project history: ask the user to move the key files to that peer out of band (never through the relay directory, and never by printing them), then `mtix config set sync.relay.dir <dir>` and `mtix sync relay attach <dir>`. A fresh peer instead follows the late-joiner sequence below.
3. Optional settings: `sync.relay.peer_id` (a stable id for a peer whose store persists; a peer whose store was lost takes a NEW id, never the old one, which stops publishing with `RELAY_PUBLISHER_DIVERGED`), `sync.relay.poll_interval` (seconds, default 5, `0` for a tick-only peer), `sync.relay.retention_days` (default 7), `sync.relay.silent_peer_days` (default 14), `sync.relay.require_auth`, `sync.relay.max_segment_bytes`.

Only one publisher acts for a store at a time (FR-21 §6.2a): the daemon tick, the on-commit trigger, `mtix sync relay tick`, `mtix sync doctor` and `mtix sync relay reset-peer` all take the per-store lock `.mtix/data/relay-publish.lock` from the cursor read to the cursor advance. A command that finds it held waits a few seconds, then says the relay publish lock is held by another publisher and publishes nothing; nothing is wrong, run it again. `mtix sync doctor` instead reports its `relay publishing` check as passing, with the detail `publishing (another publisher holds the publish lock)`. Never delete the lock file.

**Fresh late joiner (no local tasks).** On an existing peer, run `mtix sync relay tick` and `mtix sync relay clone --export` to publish a current bootstrap snapshot. In a fresh empty directory on the joining peer, use the same project prefix and a NEW peer id (never reuse an id whose store was lost). Ask the user to copy every relay key epoch file from the existing project's `.mtix/relay/keys/` to the new project's `.mtix/relay/keys/` out of band, after `init`: directory mode 0700, files mode 0600; never print keys or copy them through the relay. Before cloning, stop any daemon in the new project. Reusing the id of a lost store makes publishing stop with `RELAY_PUBLISHER_DIVERGED`. A relay made with `--no-auth` has no key files to copy, so skip the key step for it.

Do not run `mtix sync relay attach` in this sequence, before or after clone. It checks local history against the relay's recorded history, refuses an empty project with `RELAY_NO_SHARED_PROJECT`, and importing a snapshot does not establish that history anchor. Clone and tick work without attach. The `RELAY_NO_SHARED_PROJECT` hint points to this clone-first join; preserve any existing project and use a fresh empty directory. For a relay initialized with `--no-auth`, the warning says “Every peer must set sync.relay.require_auth=false”: on every peer run `mtix config set sync.relay.require_auth false` before clone or tick. This setting does not require attach.

```bash
mtix init <PREFIX>
mtix config set sync.relay.peer_id <new-peer-id>
# Copy the relay key epoch files now, as described above.
mtix config set sync.relay.dir <dir>
mtix sync relay clone
mtix sync relay tick
```

If clone reports an invalid peer id in `exported_by`, `positions` or `pub_epochs`, it refuses the whole snapshot before importing any rows. The error identifies the field and the id. Ask a current peer to run `mtix sync relay clone --export`, then retry `mtix sync relay clone` on the joiner. If clone still names the same snapshot, stop and give the filename and error to the relay maintainer. Clone selects the filename that sorts last.
<!-- END RELAY LATE JOINER -->

**Provisional ids on clone and import.** A relay-attached store or a relay clone keeps provisional ids; an incoming id that a different local task already holds is refused as a uid conflict with nothing imported, so do not retry, keep the store and escalate, because the id is uid-tailed and a holder usually means a corrupt or crafted file or an earlier import with --force-rename.

**Use.** `mtix daemon` carries the relay on every pass. A peer with no resident daemon (a turn-driven agent, a scheduled job) runs `mtix sync relay tick` at session start, whenever it wants to exchange work, and once at session end; it converges on its next tick and is not degraded. `mtix sync relay clone --export` writes a bootstrap snapshot for a late joiner. `clone` imports only into a project that holds no tasks or one that does not sync. A peer that holds tasks and already syncs (it has published or ingested through a relay, or a hub is configured) is refused before anything is written, because a merge would keep its local values with no sync event and skip the events that correct them; see the `mtix sync relay clone` refused row of the troubleshooting table. When a clone into a project that does not sync lists conflicts it writes nothing; rerun it with `--prefer theirs|ours`, or `--theirs ID,ID` and `--ours ID,ID`, after the user decides.

**Verify.** Run `mtix sync doctor` (`--json` for machine-readable rows). With `sync.relay.dir` unset it passes `relay configured`; when set, it adds `relay reachable`, `relay record`, `relay key`, `relay publishing`, `relay peers`, `relay continuity`, `relay poll cadence`, `relay snapshots` and `relay privacy`. Most failing rows print the fix on a `fix:` line; `relay key` on `RELAY_META_CORRUPT`, `relay publishing` with no local store and an error without a registry code print the error alone, so report that to the user and do not guess; run doctor again after each fix. `mtix sync relay status --json` lists peers, positions and outstanding problems.

**Troubleshoot.**

| Symptom (code) | Meaning | Fix |
|---|---|---|
| `relay reachable` fails | The directory is unmounted or missing | Mount it, or clear the key if this peer no longer uses the relay |
| `relay root` row reads `INFO: ... is a symlink` | `sync.relay.dir` itself is a symlink (for example to a mounted drive). This is allowed: it is not a failure and not `RELAY_SYMLINK` | Nothing to fix. Every relay command resolves the root once and works under the real path the row names (`--json` carries the same row) |
| Any command that opens the relay stack (`mtix sync relay tick`, the daemon relay phase, `republish`, `reset-peer`, `mtix sync doctor`) or `mtix sync relay clone --export` fails at open (`RELAY_SYMLINK`) | `peers/`, `peers/<peer-id>/`, `peers/<peer-id>/segments/` or `bootstrap/` inside the relay directory is a symlink (the relay root itself may be a symlink and is followed); mtix refuses before creating anything and never follows it | Inspect the named path with `ls -ld`. Ask the user before changing it: a link planted by other software on the shared medium is the cause to look for. Move it aside or replace it with a real directory only with the user's approval, then rerun the command. mtix never follows or deletes a symlink |
| `RELAY_SEGMENT_CORRUPT` | The reader stopped on damaged records or an incomplete header (including an empty file) in a sealed segment. A later segment from that peer seals its predecessor. An incomplete header in the active tail is retried on the next poll. A publisher restarted after a kill during segment creation replaces its own header-incomplete newest segment, so no operator step is needed | Restore the original segment file under that peer's `segments/` from a backup of the relay medium if one exists (the next `mtix sync relay tick` resumes by itself, also when the damage was inside a record after a valid prefix of the segment). In this build nothing else recovers a damaged segment that stays on the medium, so if no backup exists tell the user. `mtix sync relay republish` and `reset-peer` do NOT clear it: they write after the damaged segment and the reader stops at it first. A new project cloned from a snapshot does not clear it either: its reader starts at the first segment and stops at the damaged file again, whichever project exported the snapshot. A sealed segment whose complete header arrives later (for example a medium that delivers the later file first) clears on the next tick with no recovery step. Never delete or hand-edit segment files |
| `RELAY_MEDIUM_UNREADABLE` (`relay medium` fails; `mtix sync relay status` shows `stall_code`) | A relay segment or directory of that peer could not be opened, listed or read because of a permission or I/O error (for example `permission denied`, `input/output error`), so only that peer stalls at its banked position and other peers keep ingesting. It is not damage: the bytes were never read. The message names the relay-relative path and the error class, never content | Check that the relay directory is mounted and readable by this user (permissions, mount state, a failing disk or share), then rerun `mtix sync relay tick`; the stall clears on the next successful read with no republish or clone |
| `relay continuity` fails (`RELAY_GAP`) | A segment of that peer's stream is missing from the relay (deleted, lost by the medium, or never published), so this peer ingests nothing past the hole and stays behind. `mtix sync relay tick` prints the same stall naming the peer and the missing relay sequences | `mtix sync relay republish` and `reset-peer` do NOT clear it: they write after the hole and the reader stops at the hole first. Restore the missing segment file under that peer's `segments/` from a backup of the relay medium if one exists (the next `mtix sync relay tick` resumes by itself). Otherwise ask the user, then rejoin as a NEW peer in a new project, from a snapshot exported by a project that has already ingested past the hole (on that project `mtix sync relay status --json` must show the holed peer's `ingested_rs` at or beyond the last missing relay sequence the stall names) or by the peer that published the stream, if its own store still holds the events it published (a snapshot stamps that peer's own stream at its published head). That project runs `mtix sync relay clone --export`; the new project then runs `mtix sync relay clone` (the row below for a refused `mtix sync relay clone` has the steps). A snapshot exported by the stalled project stalls again at the same hole. If no such project exists, only restoring the file recovers it, so tell the user. Never delete or hand-edit segment files; run `mtix sync doctor` again after the recovery |
| `mtix sync relay tick` (or the daemon) fails with `apply relay record <peer> rs <n>: ...` or `check uid of relay record ...` | A LOCAL store error met while applying a valid record: the database was busy or locked, the disk was full, an I/O error, or the poll was cancelled. This is not a verdict about the record: it is never quarantined (no `relay quarantined records` row) and the ingest cursor stays before it, so nothing is skipped and the record applies exactly once after recovery. Records after it in that peer's stream wait too | Free disk space or end the other process holding the database, then run `mtix sync relay tick` again; the next successful poll applies the record by itself. If the error names a fail-stop (`store is in fail-stop after a fatal storage error`), restart the mtix process once space is free, then run `mtix sync relay tick`. Do not run `mtix sync quarantine resolve` for it (there is no row), and never edit the relay or delete segment files |
| `relay continuity` warns (`not fully checked`) | The doctor could not read one peer's stream to its newest segment (an unreadable or damaged segment file, or a key epoch this peer lacks), so a hole beyond that segment is not ruled out; the row is a WARN, never a pass, and the report still exits 0 | Run `mtix sync relay tick`: it names the stalled peer, the code and its recovery (`RELAY_SEGMENT_CORRUPT`, `RELAY_KEY_ABSENT`, or `RELAY_MEDIUM_UNREADABLE` when the segment file cannot be read: make the relay directory readable by this user, then rerun the tick); apply that recovery only when the user asks, then run `mtix sync doctor` again until the row passes. Never delete or hand-edit segment files |
| `RELAY_KEY_ABSENT` | This peer lacks a key epoch | Ask the user to install the missing key epoch under `.mtix/relay/keys/` (mode 0600) |
| `RELAY_FOREIGN_ENTRY` | A file that is not a relay file sits in the directory | Ask the user to remove it; mtix never deletes it |
| `mtix sync doctor` fails `relay quarantined records`, or `mtix sync quarantine list` shows a row with source `relay` | Relay ingest skipped a record from an authenticated peer that could not be applied (for example two peers took the same task number). The record is stored (never lost) and the peer's ingest cursor moved past it, so it is not applied | Run `mtix sync quarantine list --json`: the `relay` object holds the peer, relay sequence and the record `payload`. A skipped ROOT task creation on a peer with a relay and no hub is the exception: roots need a hub, so `mtix sync quarantine resolve --recreate` is refused there and the row stays open. On that peer run `mtix sync quarantine resolve --handle <handle> --accept --reason "<why>"`, then create the root again on a hub-connected peer (a peer with a hub DSN) with `mtix create`, reading the record's content with `mtix sync quarantine list --json`; it reaches this peer through the relay. The author peer still holds its own original root, so once the new root arrives it holds both copies: close one with `mtix cancel <id> --reason "duplicate of <other-id>"`. `mtix doctor` prints this fix for such a row. A deployment where no peer has a hub cannot create a root task at all, so a skipped root there is only accepted. For any other skipped task creation, run `mtix sync quarantine resolve --handle <handle> --recreate --reason "<why>"`: it creates the task again under a new id with the same content, in one transaction with marking the row resolved. A recreate adds a NEW task that syncs to every peer, including the author peer, which still holds the original under its own id and so holds both copies: on the author peer close one of the two with `mtix cancel <id> --reason "duplicate of <other-id>"` (resolve prints the new id, and `mtix sync quarantine list --json` keeps it as recreated_as). If the author peer still holds the task and nobody here needs it, accept the record instead. For any other op, read the payload, then `mtix sync quarantine resolve --handle <handle> --accept --reason "<why>"`, which keeps the record stored and unapplied. A record settled by accept stays stored only in this project's store, so keep this store. A record that names a task skipped from the same peer is skipped with it (a child created under it, or a change, comment or dependency on it), and its reason names the skipped task ("its parent task" for a child, "the task it changes" for a field, status or comment change, "the task it depends on" for a dependency) and says applying it could change a different local task that has the same number; the reason does not say why the creation was skipped. Resolving the parent never releases these records. Settle a skipped child under a recreated parent with `mtix sync quarantine resolve --handle <handle> --recreate --reason "<why>"` (it is created under the parent's new id, and refused while the parent is open or accepted), and settle the others with `mtix sync quarantine resolve --handle <handle> --accept --reason "<why>"`. Settled rows stay listed as the audit trail. Never edit the database or the relay directory |
| `RELAY_PUBLISHER_DIVERGED` | The store was restored from a backup and publishing refused | Ask the user, then `mtix sync relay reset-peer` |
| `mtix sync relay clone` exits non-zero with `relay clone failed: this store already holds tasks and syncs ... nothing was imported` | The project holds tasks and already syncs; a snapshot merge would keep local values with no sync event, then move the ingest cursors past the events that would correct them | Do not retry or pass `--prefer`. Ask the user, then rejoin as a NEW peer in a new project and retire the old one: (1) here run `mtix sync relay tick` so this peer publishes the work it holds, then run `mtix sync quarantine list --json`: if any entry has source relay and relay.state open (the tick skipped a record, for this tick or an earlier one), STOP, do not continue: keep the old project, do not run `mtix sync relay retire-peer`, and settle every open relay record first: read each with `mtix sync quarantine list --json`, then choose per record. `mtix sync quarantine resolve --handle <handle> --accept --reason <why>` keeps it unapplied (use it when the author peer still holds the task), and the record then stays stored only in the old project, so keep that project. `mtix sync quarantine resolve --handle <handle> --recreate --reason <why>` (a skipped task creation only, and refused for a skipped root on a peer with a relay and no hub: there accept it, then create the root again on a hub-connected peer, because with no hub on any peer a root cannot be created at all) adds a NEW task here that syncs to every peer, including the author, who then holds both copies: on the author peer close one with `mtix cancel <id> --reason "duplicate of <other-id>"`. When none is open, start this recovery again from step 1; (2) here run `mtix sync relay clone --export` so the relay holds a snapshot that includes that work; (3) in a new project run `mtix init <PREFIX>` with the same prefix as this project; (4) set a NEW peer id there with `mtix config set sync.relay.peer_id <new-peer-id>` and never reuse this project's id (a reused id inherits the old published stream, publishing stops with `RELAY_PUBLISHER_DIVERGED` and this peer's own last work never arrives); (5) copy the relay key epoch files from `.mtix/relay/keys/` here into `.mtix/relay/keys/` there, out of band and never through the relay (directory mode 0700, files mode 0600; never print them); (6) run `mtix config set sync.relay.dir <dir>` there; (7) stop any daemon there with `mtix daemon stop`, then `mtix daemon uninstall` (for a daemon installed as an OS service, run `mtix daemon stop` first, which ends the running instance and keeps it stopped until `mtix daemon start` (on macOS it unloads the launchd job, so KeepAlive cannot restart it), then `mtix daemon uninstall`, which removes the service and succeeds when none is installed, then check that `mtix daemon status` fails, which it does for a stopped or missing service; stop a foreground `mtix daemon` or `mtix sync daemon` where it runs, with Ctrl-C or by closing its terminal; a waiter, `mtix inbox --wait`, starts a detached listener: end every waiter in that project first, then run `mtix daemon stop --listener`, which asks the listener to exit and waits until the daemon lock is free, and check that `mtix daemon status --listener` exits 10, which means the daemon lock is free and nothing runs (exit 1 is an error such as running outside a project and never means none; exit 12 means a daemon, such as a foreground `mtix daemon` or `mtix sync daemon`, still holds the lock: stop it where it runs, then check again; exit 8 means a process that could not be verified holds it); `mtix daemon status --listener` also lists the pid and the live waiters; Addressed sends publish even with every daemon stopped; retiring a peer does not disable these senders. In the project being stopped, do not run `mtix comment --to` or `mtix annotate --to`; stop the MCP server (`mtix mcp`) in its client and disable automatic restart; stop `mtix serve` where it runs (Ctrl-C in its terminal, or stop its supervisor and disable automatic restart). Pause agents, hooks and automation that can send or restart these processes. Wait for in-flight sends to finish before continuing: a send starts a push that can run for up to five minutes, so wait at least five minutes after the last send. Keep these senders stopped in the old project through retirement and never resume them there after retirement. Resume them only in the new project after the recovery checks pass, or in the old project if recovery is abandoned before retirement.), then run `mtix sync relay clone` there (attach is not part of joining, before or after clone: it needs local history and refuses an empty project with `RELAY_NO_SHARED_PROJECT`); (8) stop the daemon in the old project too with `mtix daemon stop`, then `mtix daemon uninstall` (for a daemon installed as an OS service, run `mtix daemon stop` first, which ends the running instance and keeps it stopped until `mtix daemon start` (on macOS it unloads the launchd job, so KeepAlive cannot restart it), then `mtix daemon uninstall`, which removes the service and succeeds when none is installed, then check that `mtix daemon status` fails, which it does for a stopped or missing service; stop a foreground `mtix daemon` or `mtix sync daemon` where it runs, with Ctrl-C or by closing its terminal; a waiter, `mtix inbox --wait`, starts a detached listener: end every waiter in that project first, then run `mtix daemon stop --listener`, which asks the listener to exit and waits until the daemon lock is free, and check that `mtix daemon status --listener` exits 10, which means the daemon lock is free and nothing runs (exit 1 is an error such as running outside a project and never means none; exit 12 means a daemon, such as a foreground `mtix daemon` or `mtix sync daemon`, still holds the lock: stop it where it runs, then check again; exit 8 means a process that could not be verified holds it); `mtix daemon status --listener` also lists the pid and the live waiters; Addressed sends publish even with every daemon stopped; retiring a peer does not disable these senders. In the project being stopped, do not run `mtix comment --to` or `mtix annotate --to`; stop the MCP server (`mtix mcp`) in its client and disable automatic restart; stop `mtix serve` where it runs (Ctrl-C in its terminal, or stop its supervisor and disable automatic restart). Pause agents, hooks and automation that can send or restart these processes. Wait for in-flight sends to finish before continuing: a send starts a push that can run for up to five minutes, so wait at least five minutes after the last send. Keep these senders stopped in the old project through retirement and never resume them there after retirement. Resume them only in the new project after the recovery checks pass, or in the old project if recovery is abandoned before retirement.), so it stops publishing under the retired id; in the old project only, record its current value with `mtix config get sync.push_on_addressed_send`, then run `mtix config set sync.push_on_addressed_send false`, which every addressed send rereads, so it covers the CLI, MCP and serve (a send made with it off still commits locally and is not published, so keep to the stops above); if recovery is abandoned before retirement, restore the recorded value there with `mtix config set sync.push_on_addressed_send <recorded value>`, never an assumed true; then run `mtix sync relay tick` in the new project, which publishes under the new id and re-reads the old id's stream from the start (replaying it is harmless); (9) verify there with `mtix list --json --all-projects --limit 100000 --fields uid`, and run the same command in the old project: in each project the number of `uid` entries read must equal its `total` (otherwise the read was truncated: STOP, do not continue: restart the daemon in the old project with `mtix daemon install` (for a service removed with `mtix daemon uninstall`, run `mtix daemon install` again; start a foreground daemon again where it ran), restore the old project's recorded `sync.push_on_addressed_send` value with `mtix config set sync.push_on_addressed_send <recorded value>`, and keep using the old project, leave the new project unused (delete nothing), do not run `mtix sync relay retire-peer`, and ask the project maintainer, telling them the new project's peer id), and compare by the `uid` field, never by id or title: if the new project lacks any uid the old project holds, STOP, do not continue: restart the daemon in the old project with `mtix daemon install` (for a service removed with `mtix daemon uninstall`, run `mtix daemon install` again; start a foreground daemon again where it ran), restore the old project's recorded `sync.push_on_addressed_send` value with `mtix config set sync.push_on_addressed_send <recorded value>`, and keep using the old project, leave the new project unused (delete nothing), do not run `mtix sync relay retire-peer`, and ask the project maintainer, telling them the new project's peer id; (10) only when the checks of steps 1 and 9 passed, run `mtix sync relay retire-peer <old-peer-id>` there so the retired id no longer holds the prune window (`mtix config get sync.relay.peer_id` in the old project shows it; unset means the machine id: read the `this peer` line of `mtix sync relay status` in the old project), then stop using the old project. Or, if the peer was not pruned past, take missed events with `mtix sync relay tick` instead |
| `relay snapshots` fails | A bootstrap snapshot is a full plaintext copy of a store left in the directory | Ask the user to remove it once every joiner has imported it |
| `relay poll cadence` fails | `sync.relay.poll_interval` exceeds the silence threshold | Lower `sync.relay.poll_interval` or raise `sync.relay.silent_peer_days` |

If relay metadata reports `RELAY_META_CORRUPT` at `key_epochs[i]`, entry `i` (counting from zero) repeats or precedes the previous epoch. The error names the cause (`key_epochs not strictly increasing`) and the two epochs. While `relay.json` is refused, a peer that holds a verified copy (`.mtix/relay/relay.verified.json`, recorded by `mtix sync relay init`, `attach`, `clone` or its first healthy `mtix sync relay tick`) keeps publishing and ingesting from it, loudly: tick prints `<CODE>: relay.json refused (...); moving data from this peer's verified copy`, `mtix sync relay status` shows `meta_source` and `meta_fallback`, and `mtix sync doctor` fails the `relay record` row with the exact fix. Attach of new peers, rotate-key, retire-peer and clone import stay refused. A peer with no verified copy stops until `relay.json` is repaired; each store keeps its events. `mtix` never repairs the file. Ask the user, then restore `relay.json` in the relay directory from a backup of the relay medium, or by installing `.mtix/relay/relay.verified.json` from the attached peer whose `mtix sync relay status` shows the highest key epoch as `relay.json` with mode 0644 (move the refused file aside, never delete it). Never sort, delete or edit `key_epochs` entries: that rewrites rotation history readers have already crossed, and never print or paste a key file. Then run `mtix sync doctor` until the `relay record` row passes.

**Relay record: the verified copy.** Every peer keeps a local, non-secret copy of the relay's `relay.json` (`.mtix/relay/relay.verified.json`, with a binding file `.mtix/relay/relay.verified.bind.json` naming the relay id and the canonical relay directory; both mode 0600, written atomically). It is recorded only after the attach handshake passes, and replaced only by a legal successor (the same relay, `key_epochs` only appended, retired peers free to change). A copy is never deleted by mtix; `mtix sync doctor` prints the relay id and first-event anchor it pins. This is how `relay.json` damage on a shared medium stops blocking data flow between attached peers. Configure: nothing to set; run `mtix sync relay attach <dir>` (or `init`, or `clone` for a fresh joiner), or just run `mtix sync relay tick` once on a healthy relay and a peer attached before this feature records its copy itself. Verify: `mtix sync doctor --json`, row `relay record`. Cost: no extra reads of the relay on a healthy pass and no contact with a hub, so nothing wakes a database that scales to zero. Fixes by case, each printed by doctor (restore text below is the exact doctor text):
- Medium refused, this peer has a copy (fallback): `relay record` fails with the code and says it keeps working from the copy. Fix: `restore relay.json in the relay directory from a backup of the relay medium, or by installing .mtix/relay/relay.verified.json from the attached peer whose mtix sync relay status shows the highest key epoch as relay.json with mode 0644 (move the refused file aside, never delete it); never sort, delete or edit key_epochs entries. Then run mtix sync doctor until this row passes`
- Medium refused, no copy (a peer attached before this feature): data flow on this peer stops until the file is repaired. Fix: `restore relay.json as follows: restore relay.json in the relay directory from a backup of the relay medium, or by installing .mtix/relay/relay.verified.json from the attached peer whose mtix sync relay status shows the highest key epoch as relay.json with mode 0644 (move the refused file aside, never delete it); never sort, delete or edit key_epochs entries. Then run mtix sync doctor until this row passes; then run mtix sync relay tick; it records the verified copy`
- The relay at the bound directory has another relay id: `if the new relay was created on purpose at this directory, run mtix sync relay attach <dir> (a clone-joined peer: mtix sync relay clone into a new, empty store); otherwise relay.json was replaced: restore the old relay: restore relay.json in the relay directory from a backup of the relay medium, or by installing .mtix/relay/relay.verified.json from the attached peer whose mtix sync relay status shows the highest key epoch as relay.json with mode 0644 (move the refused file aside, never delete it); never sort, delete or edit key_epochs entries. Then run mtix sync doctor until this row passes`
- `sync.relay.dir` points somewhere other than the directory the copy is bound to: `this peer's verified copy is bound to another directory. Point sync.relay.dir back at it (mtix config set sync.relay.dir <bound dir>), or, if the relay moved, restore relay.json there from the highest-epoch copy and run mtix sync relay tick; it rebinds after the handshake passes`
- The medium validates but this peer's copy of the same relay disagrees with it (projects or creation fields): `if mtix sync relay status on other attached peers shows the medium's relay.json, this peer's copy is wrong: move .mtix/relay/relay.verified.json and .mtix/relay/relay.verified.bind.json aside (never delete them), then run mtix sync relay tick; it records a fresh copy after the handshake. Otherwise restore relay.json as follows: restore relay.json in the relay directory from a backup of the relay medium, or by installing .mtix/relay/relay.verified.json from the attached peer whose mtix sync relay status shows the highest key epoch as relay.json with mode 0644 (move the refused file aside, never delete it); never sort, delete or edit key_epochs entries. Then run mtix sync doctor until this row passes`
- A peer without a copy whose handshake failed (a WARN, the peer runs as before): `compare relay_id and projects in mtix sync relay status --json on this peer with an attached peer whose relay record row passes. If the medium's relay.json is wrong, restore it: restore relay.json in the relay directory from a backup of the relay medium, or by installing .mtix/relay/relay.verified.json from the attached peer whose mtix sync relay status shows the highest key epoch as relay.json with mode 0644 (move the refused file aside, never delete it); never sort, delete or edit key_epochs entries. Then run mtix sync doctor until this row passes, then run mtix sync relay tick. If this store's first event differs from the relay's, this store is a different project: stop syncing it and run mtix sync relay clone into a new, empty store`
- The medium adds a key epoch this peer lacks (`RELAY_KEY_ABSENT`): the peer keeps signing under its current epoch; copy the new key epoch into the relay keys directory out of band (mode 0600) and run `mtix sync relay tick`.
Rotate-key: `Keep key epoch <N> installed on every peer until every peer's mtix sync relay status shows key epoch <N+1> and pruning has passed the last frame signed under epoch <N>; a peer without the new key keeps signing under <N>.` Security note: the copy pins the relay on first use. A clone joiner trusts the relay directory at the moment it clones (the snapshot carries no history anchor), so clone only from a relay directory you trust; `mtix sync doctor` shows the pinned relay id and first-event anchor to compare with another peer.

**Recover.** These are operator actions: surface the situation, then run one only when the user asks. `mtix sync relay reset-peer` (after a restore; `--base-rs` and `--floor` are optional), `mtix sync relay retire-peer <peer-id>` (drops a vanished peer from the prune quorum; check `mtix sync doctor` first, because retiring a peer that returns prunes history it still needs), `mtix sync relay rotate-key` (installs the next key epoch) and `mtix sync relay republish --from <rs>` (re-emits into fresh segments and is safe to repeat).

**Never.** Read, print, paste or commit a relay key. Copy a key through the relay directory. Edit or delete files in the relay directory by hand. Put one `.mtix` on a shared mount. Treat the relay as encrypted: records are authenticated but not encrypted, and the key authenticates the fleet rather than one peer (see `docs/SECURITY-MODEL.md`).

## When to ask the user

Stop and ask the user, with the exact command, when: setup needs a database role, a grant, a revoke or a password; a DSN or CA bundle must be set; doctor names a fix that only the table owner or a role administrator can run; a repair, a harden `--apply` or a `mtix sync reconcile` is the next step; events stay unacknowledged or held after the fixes above; or the same failure comes back after you fixed it. Give the user the check name, the error line without any credential, and what you already tried.

## Never

- Never read, print, paste or commit a credential, and never put one in a tracked file, a ticket, a comment, a commit or chat.
- Never use the owner's or an administrator's credential for daily sync.
- Never run `mtix sync push --force` or `mtix sync repair --status --apply` unless the user asks for it.
- Never run `mtix sync reconcile --discard-local` yourself: it deletes local tasks and unpushed changes, needs `mtix sync push` and `pending` 0 first, and needs the ticket count typed at an interactive terminal, so it cannot run unattended. Ask the user to run it.
- Never run `mtix sync harden --apply` before the user approves the dry run, and never run `mtix sync harden` from a hook, a push or the daemon.
- Never start a timer or interval sync against a database that pauses when idle without telling the user the cost.
- Never edit `.mtix` data, `.mtix/tasks.json` by hand, or the hub's tables, and never delete quarantine rows.
- Never run `mtix sync mark-restored` more than once for one restore.
