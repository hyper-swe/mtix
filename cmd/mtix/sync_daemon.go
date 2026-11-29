// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/procinfo"
	"github.com/hyper-swe/mtix/internal/store/postgres/transport"
)

// daemonPIDFilename is the diagnostic PID marker under .mtix/.
// Lifetime authority belongs to data/sync.daemon.lock (FR-18.18).
const daemonPIDFilename = "sync.daemon.pid"

// daemonDefaultIntervalSec is the FR-18 design default: pull every
// 30 seconds. Configurable via --interval for development.
const daemonDefaultIntervalSec = 30

// newSyncDaemonCmd creates `mtix sync daemon`. The opt-in background
// pull loop per FR-18 / MTIX-15.7.5.
//
// The daemon is a simple foreground process that pulls every N
// seconds until killed. systemd / launchd handle lifecycle (the
// '--install' subcommand generates unit files; documenting how to
// register them is a 15.12 docs concern).
//
// Idempotent start takes the shared lifetime OS lock. Contention exits
// cleanly; only the owner removes its matching diagnostic PID on shutdown.
func newSyncDaemonCmd() *cobra.Command {
	var (
		insecureTLS   bool
		intervalSec   int
		install       bool
		dispatchHooks bool
	)
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Run a background pull loop (FR-18, opt-in)",
		Long: `DEPRECATED: use 'mtix daemon' — the first-class dispatcher loop
(FR-20) that pulls AND fires hooks by default at a seconds cadence.
This spelling is kept as an alias for one release.

Run a foreground process that pulls events from the BYO Postgres
hub every N seconds (default 30) until killed. Intended for systemd
or launchd supervision; this command does NOT fork itself.

Idempotent start: a lifetime OS lock at .mtix/data/sync.daemon.lock
excludes both daemon spellings. Lock contention exits cleanly. The
PID file is diagnostic and removed only by its matching owner.

Use --install to print a systemd unit (linux) or launchd plist
(darwin) ready to be installed by the user.`,
		Args: syncExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			if install {
				return printDaemonInstallStub(cmd.OutOrStdout())
			}
			return runSyncDaemon(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(),
				args, transport.Options{InsecureTLS: insecureTLS}, intervalSec, dispatchHooks)
		},
	}
	cmd.Flags().BoolVar(&insecureTLS, "insecure-tls", false,
		"Allow weaker TLS modes only when every host the connection may use is loopback or a local socket (development only)")
	cmd.Flags().IntVar(&intervalSec, "interval", daemonDefaultIntervalSec,
		"Pull interval in seconds")
	cmd.Flags().BoolVar(&install, "install", false,
		"Print a systemd unit / launchd plist for supervised install")
	cmd.Flags().BoolVar(&dispatchHooks, "dispatch-hooks", false,
		"After each pull, fire this host's hooks for undispatched events of ANY "+
			"origin (FR-20, deduped per host by the dispatch ledger). A hook fires "+
			"on every host whose hooks.yaml configures it — placement is designation")
	return cmd
}

func runSyncDaemon(ctx context.Context, stdout, stderr io.Writer,
	args []string, opts transport.Options, intervalSec int, dispatchHooks bool, control ...daemonPassControl,
) (retErr error) {
	defer func() { retErr = errors.Join(retErr, closeDaemonLogger()) }() // closes last, after the exporter stops logging
	if err := syncDaemonPreflight(stderr, args); err != nil {
		return err
	}
	if intervalSec <= 0 {
		intervalSec = daemonDefaultIntervalSec
	}

	owner, err := startDaemonOwnership(stderr, "mtix sync daemon", app.mtixDir)
	if err != nil || owner == nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, owner.release()) }()
	armDaemonLogger() // MTIX-259.2: the deprecated alias shares the capped log and the lock

	// Mirror parity per FR-15.3 / MTIX-26.1: pulled events mutate the
	// local store, so the daemon needs the same on-commit export wiring
	// as the MCP server and serve — its mutations must reach tasks.json
	// without a process exit.
	defer wireMirrorExporter(app.logger)()

	if dispatchHooks {
		fmt.Fprintf(stdout, "mtix sync daemon: hook dispatcher — "+
			"this host's hooks fire for events of any origin after each pull\n")
	}
	fmt.Fprintf(stdout, "mtix sync daemon: started (PID %d, interval %ds)\n",
		os.Getpid(), intervalSec)

	// pullThenDispatch runs one pull then one ledger dispatch pass (FR-20):
	// hooks configured on THIS host fire for the events the pull just brought
	// in — and any other undispatched events, whatever their origin — deduped
	// per (hook,event) by the dispatch ledger. Dispatch runs AFTER the pull so
	// the synced events are already in the local journal; it never blocks or
	// fails the loop.
	if dispatchHooks {
		app.hooksDisp.MarkDaemon() // daemon trigger under the exec-dispatch policy
	}
	// Same FR-21 §6.6 ordering as `mtix daemon`: publish → ingest →
	// dispatch, so a hub-and-relay peer converges on both transports in
	// one pass.
	pullThenDispatch := func() daemonPullOutcome {
		drainPendingMirror(ctx, stderr)
		outcome := runOneDaemonPull(ctx, stderr, args, opts)
		maybeRunRelayPhase(ctx, stderr)
		if dispatchHooks && app.hooksDisp != nil {
			app.hooksDisp.Dispatch(ctx)
		}
		return outcome
	}

	return runDaemonPassLoop(ctx, stdout, stderr, daemonLoopPlan{label: "mtix sync daemon", interval: intervalSec, pass: func(bool) daemonPullOutcome { return pullThenDispatch() }, controls: control})
}

// syncDaemonPreflight holds the checks mtix sync daemon makes before it
// starts: an mtix project with a local store, and no DSN on the command
// line. The DSN refusal comes from resolveSyncDSN and happens here, before
// the loop, which would otherwise retry the refused pull forever
// (FR-18.16, MTIX-95.15).
func syncDaemonPreflight(stderr io.Writer, args []string) error {
	if app.mtixDir == "" {
		return fmt.Errorf("mtix sync daemon: not in an mtix project")
	}
	if app.store == nil {
		return fmt.Errorf("mtix sync daemon: local store not initialized")
	}
	if _, err := resolveSyncDSN(args); errors.Is(err, transport.ErrPositionalDSN) {
		return wrapSyncErr(stderr, "dsn", err)
	}
	return nil
}

// daemonPullControl observes transport and reports under exchange ownership (MTIX-112.20.7).
type daemonPullControl struct {
	onConnect func(context.Context)
	onOutcome func(daemonPullOutcome)
}

// daemonPullInput is the input of one daemon pull: its stdout is discarded, so
// the local tasks it moves are logged (MTIX-112.17.16.39).
func daemonPullInput(stderr io.Writer, args []string, opts transport.Options, control []daemonPullControl) syncPullInput {
	req := syncPullInput{stdout: io.Discard, stderr: stderr, args: args, opts: opts, limit: pullDefaultBatchSize,
		onMoves: logPullMoves(app.logger)}
	if len(control) > 0 {
		req.onConnect = control[0].onConnect
		req.onOutcome = control[0].onOutcome
	}
	return req
}

// runOneDaemonPull retains the existing 60s bound and nonfatal logging (MTIX-112.20.7).
func runOneDaemonPull(ctx context.Context, stderr io.Writer, args []string, opts transport.Options,
	control ...daemonPullControl,
) daemonPullOutcome {
	pullCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req := daemonPullInput(stderr, args, opts, control)
	outcome, err := executeSyncPull(pullCtx, req)
	if err != nil {
		fmt.Fprintf(stderr, "mtix sync daemon: pull error (will retry): %s\n", scrubSyncText(err.Error()))
	}
	return outcome
}

// daemonPIDFileLive is a read-only diagnostic liveness probe. It grants no
// singleton authority and never deletes stale or malformed markers.
func daemonPIDFileLive(mtixDir string) (bool, int, error) {
	return daemonPIDFileLiveWith(procinfo.Info, mtixDir)
}

// daemonPIDFileLiveWith is daemonPIDFileLive with an injected process lookup. The pid counts
// as live only when it is this project's mtix daemon (D11); see pidIsLegacyDaemon.
func daemonPIDFileLiveWith(lookup procLookup, mtixDir string) (bool, int, error) {
	path := filepath.Join(mtixDir, daemonPIDFilename)
	body, err := os.ReadFile(path) //nolint:gosec // path constructed from caller-supplied mtixDir
	if errors.Is(err, os.ErrNotExist) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("read pid file: %w", err)
	}
	pid, err := strconv.Atoi(string(body))
	if err != nil {
		// Diagnostic only: never delete a marker without lifetime ownership.
		return false, 0, nil
	}
	if !pidLive(pid) || !pidIsLegacyDaemon(lookup, pid, filepath.Dir(mtixDir)) {
		// A reused pid held by another program is stale, not a live legacy service (D11).
		return false, 0, nil
	}
	return true, pid, nil
}

// pidLive checks whether a process with the given PID is alive.
// Cross-platform: signal 0 doesn't deliver but errors if the
// process is gone.
func pidLive(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// Signal(0) is a no-op signal that returns an error iff the
	// process no longer exists. On Unix this works; on Windows
	// FindProcess always succeeds, so the signal call is the real
	// liveness probe.
	if err := proc.Signal(syscall0()); err != nil {
		return false
	}
	return true
}

// writeDaemonPID atomically writes the PID file with mode 0600.
func writeDaemonPID(mtixDir string, pid int) error {
	path := filepath.Join(mtixDir, daemonPIDFilename)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(pid)), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// printDaemonInstallStub emits a minimal systemd unit / launchd plist
// stub. The user is expected to fill in paths and DSN secret refs
// before installing. v1 keeps this minimal; the workflow doc in 15.12
// fills in the per-platform install steps.
func printDaemonInstallStub(w io.Writer) error {
	fmt.Fprintln(w, "# systemd (linux) — copy to /etc/systemd/system/mtix-sync-daemon.service")
	fmt.Fprintln(w, "[Unit]")
	fmt.Fprintln(w, "Description=mtix sync daemon")
	fmt.Fprintln(w, "After=network-online.target")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "[Service]")
	fmt.Fprintln(w, "Type=simple")
	fmt.Fprintln(w, "WorkingDirectory=/path/to/your/project")
	fmt.Fprintln(w, "ExecStart=/usr/local/bin/mtix sync daemon")
	fmt.Fprintln(w, "Environment=MTIX_SYNC_DSN=<set this from a secrets manager>")
	fmt.Fprintln(w, "Restart=on-failure")
	fmt.Fprintln(w, "RestartSec=10")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "[Install]")
	fmt.Fprintln(w, "WantedBy=multi-user.target")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "# launchd (macOS) — copy to ~/Library/LaunchAgents/com.hyperswe.mtix-sync.plist")
	fmt.Fprintln(w, "# (placeholder; see https://github.com/hyper-swe/mtix/blob/main/docs/SYNC-DESIGN.md)")
	return nil
}
