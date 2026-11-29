// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/oplocal"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/postgres/transport"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// DoctorCheck is one row in the doctor's report. Warn marks a passing
// check that needs attention: it is shown as WARN and keeps the doctor's
// exit code 0 (MTIX-95.1). Fix is the command that addresses the check,
// and Findings carries the hub-privileges check's findings. The three are
// omitted when empty, so the other checks marshal as before. Skipped marks a
// check that did not run; it is not a passing or failing diagnosis (MTIX-217).
type DoctorCheck struct {
	LastContact    *oplocal.HubContact          `json:"last_contact,omitempty"`
	Recent         []oplocal.Alert              `json:"recent,omitempty"`
	PendingExports *service.PendingExportStatus `json:"pending_exports,omitempty"`
	Name           string                       `json:"name"`
	Pass           bool                         `json:"pass"`
	Warn           bool                         `json:"warn,omitempty"`
	Skipped        bool                         `json:"skipped,omitempty"`
	Detail         string                       `json:"detail,omitempty"`
	Fix            string                       `json:"fix,omitempty"`
	Findings       []transport.PrivilegeFinding `json:"findings,omitempty"`
	Reply          *service.ReplyStatus         `json:"reply,omitempty"`
}

// DoctorReport aggregates local, Postgres hub, and relay health checks
// (FR-18 and FR-21). Hub checks cover reachability, schema, triggers, and
// privileges. Relay checks cover configuration and, when configured, directory
// reachability, relay metadata, and peer health. The checks reported depend on
// configuration and what the doctor can reach, so there is no fixed count.
type DoctorReport struct {
	OverallPass bool          `json:"pass"`
	Checks      []DoctorCheck `json:"checks"`
}

// errDoctorChecksFailed is returned by runSyncDoctor when one or more
// health checks fail. The cobra wrapper translates this into exit
// code 2 (distinguishing failed-checks from invalid-arguments). Tests
// observe the sentinel without the process being killed.
var errDoctorChecksFailed = errors.New("doctor checks failed")

// syncDoctorLong describes the local, hub, and relay checks, the hub
// connect budget, and when a check warns or fails.
const syncDoctorLong = `Run health checks for the local store, the BYO Postgres hub, and the relay.
There is no fixed number of checks: the report depends on configuration
and what the doctor can reach.

Local and hub checks include:

  PG reachable           - opens pool + Ping
  Schema current         - sync_projects table exists with expected columns,
                           the hub has migration 017 (it stamps every
                           event's restore epoch and records restore
                           collisions itself), the connecting role can
                           execute record_restore_collision, unless it
                           owns the sync tables, holds no INSERT on
                           sync_node_collisions, and the node-number
                           registry index, when present, is valid and ready
  Queue draining         - no events older than 1h still in pending
                           (held push events aside; the held push events
                           check lists them)
  Pending exports        - local mirror requests, count and oldest age;
                           warns after 1h; run mtix list for protected
                           import-first recovery (refusals need resolution)
  No orphan applied      - every applied_event has a matching node OR tombstone
  Board matches sync log - on a project that syncs, the board holds every
                           task the local sync log creates; a pull cannot
                           restore a missing one, so the fix rebuilds the
                           board from the hub
  Quarantined events     - no pulled event is held in the local quarantine;
                           each pull retries them ('mtix sync quarantine list')
  Valid node ids         - warns when a local task id is outside the node id
                           grammar; names each task, its uid and the fix
  Unique node uids       - no two tasks share a uid; names each uid, its tasks
                           and the recovery (see 'mtix verify')
  sync.hub-contact       - last pull outcome: success or safe failure
                           class and exact fix; --json includes last_contact
                           with at, route (poll or explicit pull), ok and failure-only error_class;
                           this local outcome check contacts no hub
  sync.exchange-record   - local received provenance and recorded omission;
                           this check does not contact the hub
  Held push events       - push holds no event the hub would refuse (such as
                           a field over the 64 KB sync limit) or that
                           depends on a held task creation; names the fix
                           for each ('mtix sync quarantine list')
  Self-replay conflict rows - informational, always PASS: counts conflict rows
                           written before 0.5.4 by the replay of this store's
                           own events; they are not conflicts and are not
                           counted; fix: none required; inspect with
                           'mtix sync conflicts list --all'
  board.id               - one committed board identity; a hub board also
                           needs a known local hub observation
  board.hub-identity-changed - warns when the observed hub differs from
                           a recorded confirmation; recovery is planned
  alerts.recent          - latest 20 operator-local counted diagnostics;
                           never wake anyone or write the board journal;
                           this check creates no state and contacts no hub
  Operator state placement - reports the sandbox placement limitation
  Inbox envelope caps    - validates operator-local wake.json without hub contact;
                           missing or zero caps are unlimited; invalid settings
                           report the exact file-edit remedy
  Data filesystem        - warns on known network/FUSE data mounts; unavailable
                           classification is reported without claiming safe locks
  DSN secrets file mode  - .mtix/secrets is mode 0600 (when present)
  Hub triggers           - every function and trigger the hub migrations
                           define exists, every trigger executes the
                           function its migration binds, and every trigger
                           is enabled (tgenabled 'O', or 'A' for one that
                           fires always)
  Hub privileges         - which roles other than the table owner can use the
                           sync tables, and whether every TRUNCATE guard is in
                           place (the check mtix sync harden runs)

When PG reachable fails, queue draining, schema current and hub privileges
are SKIPPED with a hub-unreachable reason. Fix connectivity and run doctor
again before diagnosing the pusher. A reachable hub still fails queue
draining for eligible events pending over 1h, even if its schema check
fails. Skipped rows have pass=false and skipped=true in --json (skipped is
omitted otherwise); they do not fail the report themselves. Unified mtix
doctor maps them to INFO with the same reason. PG reachable still fails.

Each hub check allows 30 s to connect, the same budget as mtix sync init,
clone, push and pull, so a hub that is resuming from idle passes.

Schema current fails when sync_projects is missing. A hub without
migration 017 (its owner has not run mtix sync init since the upgrade) is
a WARN by default and fails in strict mode; pushes keep working. A
connecting role without EXECUTE on record_restore_collision is a WARN by
default and fails in strict mode; a push that meets a restore collision
fails until the table owner runs the printed GRANT. A connecting role
that can write collision rows, which the least-privilege list does not
grant, is a WARN by default and fails in strict mode: it holds INSERT on
sync_node_collisions or USAGE on sync_node_collisions_collision_id_seq
(a grant, or a predefined role such as pg_write_all_data), owns the
schema that holds the sync tables, can reach, through a chain of SET
ROLE and ADMIN OPTION, a role that holds either or owns that schema, or
a superuser it can then SET ROLE to, has CREATEROLE before PostgreSQL
16, or is a member of pg_execute_server_program or
pg_write_server_files. The check skips the table owner, roles that
inherit it, and superusers. Once every syncing client is upgraded, the
table owner runs the printed REVOKE for a plain grant the owner made,
and a role administrator removes each other path, which the check names
with its chain. Create events stamped with a restore epoch below 0 or
above the hub's current epoch are a WARN by default and fail in strict
mode: restore-collision checks treat each as not earlier than the
current epoch, and the table owner runs the printed UPDATE, which sets
each to the current epoch. The check names each gap and who runs each
part of the fix.

A node-number registry index (sync_events_node_registry_uidx) that is not
valid or not ready fails the check in every mode. An index that is not
ready checks no new create; one that is ready but not valid still
refuses a duplicate create, but queries do not use it and it must be
built again. The fix is mtix sync migrate --yes, run as the table owner
while the version gate is open, which drops the index and builds it
again. A hub that holds sync_events but no registry index is a WARN by
default and fails in strict mode, with the same fix, which builds the
index.

Hub triggers names each missing function or trigger, each trigger that
executes another function, and each trigger that is not enabled, with the
fix and the table owner who runs it: mtix sync init for what is missing
and for a trigger that executes another function (init replaces it in
one transaction), and the ALTER TABLE ... ENABLE TRIGGER statement it
prints for one that is not enabled. Like hub privileges, it is a WARN by
default and fails in strict mode.

Hub privileges is a WARN by default: roles other than the owner may use
the sync tables, which can be fine when the database is reachable only
from a private network; mtix sync harden restricts them. It fails only in
strict mode, when the sync.keep_roles config key is set: then it fails
whenever mtix sync harden would report a finding, not only a role outside
the list or a missing or disabled TRUNCATE guard, but also a kept role
that can grant its access on or holds a privilege another role granted
it, an mtix object owned by another role, and a membership through which
a role can reach every table. If the hub is reachable but the check cannot
run, it is a WARN by default and fails in strict mode. The check contacts
the hub only while the doctor runs.

Relay checks: when sync.relay.dir is unset, relay configured passes.
When set, the doctor checks whether the relay directory is reachable
and its relay record is readable. If both checks pass, it checks the
key, publishing, peers, medium, continuity, poll cadence, snapshots,
and privacy. Local checks also report quarantined relay records.

Exit code: 0 on all-pass, including checks that pass with a WARN; 2 if
any check fails. --json output for agents and CI consumption.`

// newSyncDoctorCmd creates `mtix sync doctor`. Exits 0 if every check
// passes, exits 2 if any fails. --json output for machine consumption.
func newSyncDoctorCmd() *cobra.Command {
	var insecureTLS bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Run sync health checks (FR-18)",
		Long:  syncDoctorLong,
		Args:  syncExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			err := runSyncDoctor(cmd.Context(), cmd.OutOrStdout(),
				args, transport.Options{InsecureTLS: insecureTLS})
			if errors.Is(err, errDoctorChecksFailed) {
				// Distinguish failed health checks (exit 2) from
				// invalid arguments / IO errors (exit 1, via main).
				// We've already printed the report; suppress cobra's
				// "Error:" prefix.
				cmd.SilenceErrors = true
				cmd.SilenceUsage = true
				os.Exit(2)
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&insecureTLS, "insecure-tls", false,
		"Allow weaker TLS modes only when every host the connection may use is loopback or a local socket (development only)")
	return cmd
}

// runSyncDoctor runs every health check and prints the report
// (FR-18, MTIX-15.7.3). The hub checks connect within syncConnectBudget,
// the budget sync itself uses (MTIX-95.7). Returns errDoctorChecksFailed
// when a check fails.
func runSyncDoctor(ctx context.Context, stdout io.Writer,
	args []string, opts transport.Options, inspectors ...func(string) (string, bool, error),
) error {
	if app.mtixDir == "" {
		return fmt.Errorf("mtix sync doctor: not in an mtix project (run 'mtix init' first)")
	}

	dsn, dsnErr := resolveSyncDSN(args)
	report := collectSyncDoctor(ctx, syncDoctorCollection{DSN: dsn, DSNErr: dsnErr,
		Postgres: true, Relay: true, Options: opts, Inspectors: inspectors})

	if app.jsonOutput {
		body, _ := json.MarshalIndent(report, "", "  ")
		fmt.Fprintln(stdout, string(body))
	} else {
		printDoctorTable(stdout, report)
	}

	if !report.OverallPass {
		return errDoctorChecksFailed
	}
	return nil
}

// appendHubReadyChecks adds the PG reachable and schema current checks
// and reports whether the hub is reachable and holds the sync tables, so
// the checks that read the hub's catalog can run. Schema current also
// checks migration 017 and the connecting role's EXECUTE on the collision
// recorder: a gap there is a WARN by default and a FAIL in strict mode,
// and leaves the later hub checks running (MTIX-95.1.7).
func appendHubReadyChecks(ctx context.Context, report DoctorReport, dsn string, dsnErr error,
	opts transport.Options,
) (DoctorReport, bool) {
	if dsnErr != nil {
		report = appendCheck(report, "PG reachable", false, "DSN: "+dsnErr.Error())
	} else {
		pgOK, detail := checkPGReachable(ctx, dsn, opts)
		report = appendCheck(report, "PG reachable", pgOK, detail)
	}

	// Schema current is only meaningful if PG is reachable.
	if dsnErr != nil || !lastCheckPassed(report) {
		return appendDoctorCheck(report, skippedHubCheck(schemaCurrentName)), false
	}
	kept, keptErr := doctorKeptRoles()
	strict := keptErr != nil || len(kept) > 0 // a value is set: strict mode was intended
	check, tablesReady := checkSchemaCurrent(ctx, dsn, opts, strict)
	return appendDoctorCheck(report, check), tablesReady
}

// appendLocalChecks adds the checks that read only the local store and
// the project directory: queue draining, then the store checks in
// sync_doctor_local.go (no orphan applied, quarantined events, unique node
// uids), held push events (MTIX-95.12), a pending import refusal
// (MTIX-112.17.16.16) and the secrets file mode.
func appendLocalChecks(ctx context.Context, report DoctorReport) DoctorReport {
	report = appendEnvelopeCapsCheck(report)
	report = appendDoctorCheck(report, checkPendingExports(ctx))
	switch {
	case doctorHubUnreachable(report):
		report = appendDoctorCheck(report, skippedHubCheck("queue draining"))
	case app.store == nil:
		report = appendCheck(report, "queue draining", false, "local store not initialized")
	default:
		drainOK, detail := checkQueueDraining(ctx, app.store)
		report = appendCheck(report, "queue draining", drainOK, detail)
	}
	report = appendLocalStoreChecks(ctx, report, app.store)
	if app.store != nil {
		report = appendWakeBudgetRewindCheck(ctx, report, app.store)
	}
	report = appendHeldPushCheck(ctx, report, app.store)
	report = appendSelfReplayConflictCheck(ctx, report, app.store)
	modeOK, detail := checkSecretsFileMode(app.mtixDir)
	return appendCheck(report, "secrets file mode", modeOK, detail)
}

func appendCheck(r DoctorReport, name string, pass bool, detail string) DoctorReport {
	return appendDoctorCheck(r, DoctorCheck{Name: name, Pass: pass, Detail: detail})
}

// appendDoctorCheck adds c to r. A failing check fails the report; a WARN,
// which passes, does not (MTIX-95.1). A skipped check does not fail it either.
func appendDoctorCheck(r DoctorReport, c DoctorCheck) DoctorReport {
	r.Checks = append(r.Checks, c)
	if !c.Pass && !c.Skipped {
		r.OverallPass = false
	}
	return r
}

func lastCheckPassed(r DoctorReport) bool {
	if len(r.Checks) == 0 {
		return true
	}
	return r.Checks[len(r.Checks)-1].Pass
}

// checkPGReachable opens a pool and pings the hub within
// syncConnectBudget, the same connect budget as sync init, clone, push
// and pull, so a hub resuming from idle passes whenever it would sync
// (MTIX-95.7).
func checkPGReachable(ctx context.Context, dsn string, opts transport.Options) (bool, string) {
	cctx, cancel := context.WithTimeout(ctx, syncConnectBudget)
	defer cancel()
	pool, err := transport.New(cctx, dsn, opts)
	if err != nil {
		return false, err.Error()
	}
	defer pool.Close()
	if err := pool.HealthCheck(cctx); err != nil {
		return false, err.Error()
	}
	return true, "ok"
}

// checkQueueDraining flags pending events older than 1 hour as a
// stuck-queue indicator. The threshold is conservative: a healthy
// pusher drains within seconds. Held push events are left out: push
// skips them on purpose, and the held-push-events check reports them
// (MTIX-95.12).
func checkQueueDraining(ctx context.Context, store *sqlite.Store) (bool, string) {
	cutoff := time.Now().Add(-1 * time.Hour).UTC().Format(time.RFC3339)
	var n int
	if err := store.QueryRow(ctx, `
		SELECT COUNT(*) FROM sync_events
		WHERE sync_status = 'pending' AND created_at < ?
		  AND NOT EXISTS (SELECT 1 FROM sync_quarantine q
		                  WHERE q.event_id = sync_events.event_id AND q.source = 'push')`, cutoff,
	).Scan(&n); err != nil {
		return false, err.Error()
	}
	if n > 0 {
		return false, fmt.Sprintf("%d events pending for >1h — pusher may be stuck", n)
	}
	return true, "ok"
}

// checkNoOrphanApplied flags applied_events rows whose target node
// doesn't exist locally. This catches a class of bugs where a node
// was deleted but its applied_events row survived.
func checkNoOrphanApplied(ctx context.Context, store *sqlite.Store) (bool, string) {
	var n int
	if err := store.QueryRow(ctx, `
		SELECT COUNT(*) FROM applied_events ae
		LEFT JOIN sync_events se ON se.event_id = ae.event_id
		LEFT JOIN nodes n ON n.id = se.node_id
		WHERE se.event_id IS NOT NULL AND n.id IS NULL
		  AND se.op_type != 'delete'`,
	).Scan(&n); err != nil {
		return false, err.Error()
	}
	if n > 0 {
		return false, fmt.Sprintf("%d orphan applied_events (event references missing node)", n)
	}
	return true, "ok"
}

// checkSecretsFileMode verifies .mtix/secrets is 0600 when present.
// File absence is fine (DSN may live in env var); only an actual
// permissions issue is a fail.
func checkSecretsFileMode(mtixDir string) (bool, string) {
	path := filepath.Join(mtixDir, transport.SecretsFilename)
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true, "secrets file absent (DSN via env var)"
	}
	if err != nil {
		return false, err.Error()
	}
	mode := info.Mode().Perm()
	if mode != transport.SecretsRequiredMode {
		return false, fmt.Sprintf("%s: %#o (want %#o)",
			path, mode, transport.SecretsRequiredMode)
	}
	return true, "ok"
}

// printDoctorTable writes one line per check, marked PASS, WARN, FAIL or SKIPPED,
// with a check's fix, when it has one, on an indented line under it
// (MTIX-95.7), and a summary that counts warnings (MTIX-95.1).
func printDoctorTable(w io.Writer, r DoctorReport) {
	warnings, skipped := 0, 0
	for _, c := range r.Checks {
		mark := "PASS"
		switch {
		case c.Skipped:
			mark = "SKIPPED"
			skipped++
		case !c.Pass:
			mark = "FAIL"
		case c.Warn:
			mark = "WARN"
			warnings++
		}
		fmt.Fprintf(w, "[%s] %-20s %s\n", mark, c.Name, c.Detail)
		if c.Fix != "" {
			fmt.Fprintf(w, "       fix: %s\n", c.Fix)
		}
	}
	fmt.Fprintln(w)
	switch {
	case !r.OverallPass:
		fmt.Fprintln(w, "one or more checks FAILED \u2014 see above")
	case skipped > 0:
		fmt.Fprintf(w, "no checks failed (%d warnings, %d skipped)\n", warnings, skipped)
	case warnings == 1:
		fmt.Fprintln(w, "all checks passed (1 warning)")
	case warnings > 1:
		fmt.Fprintf(w, "all checks passed (%d warnings)\n", warnings)
	default:
		fmt.Fprintln(w, "all checks passed")
	}
}

func checkDataFilesystem(inspectors []func(string) (string, bool, error)) DoctorCheck {
	inspect := sqlite.InspectFilesystem
	if len(inspectors) > 0 && inspectors[0] != nil {
		inspect = inspectors[0]
	}
	name, unsafe, err := inspect(filepath.Join(app.mtixDir, "data"))
	check := DoctorCheck{Name: "data filesystem", Pass: true}
	switch {
	case err != nil:
		check.Warn = true
		check.Detail = "classification unavailable: " + err.Error()
	case name == "":
		check.Warn = true
		check.Detail = "classification unavailable; reliable local locking is not verified"
	case unsafe:
		check.Warn = true
		check.Detail = name + ": network/FUSE filesystem; reliable locking is not guaranteed"
		check.Fix = "Move .mtix to a local disk; give each machine its own local store and sync through the hub"
	case !isKnownLocalFilesystem(name):
		check.Warn = true
		check.Detail = name + ": unrecognized filesystem; reliable local locking is not verified"
		check.Fix = "Keep .mtix on a local disk filesystem, or give each machine its own local store and sync through the hub"
	default:
		check.Detail = name + ": known local filesystem"
	}
	return check
}

// isKnownLocalFilesystem reports whether the classifier name is a local disk
// filesystem the store classifier emits: apfs and hfs on macOS; ext, xfs,
// btrfs, tmpfs, zfs and overlay on Linux. Windows classification is always
// unavailable, so its row always WARNs. Any other name WARNs: an unrecognized
// filesystem is not proof of reliable locking (FR-20).
func isKnownLocalFilesystem(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "apfs", "hfs", "ext", "xfs", "btrfs", "zfs", "tmpfs", "overlay":
		return true
	}
	return false
}
