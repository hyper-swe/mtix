// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// Structured exit codes per MTIX-26.8: storage failure classes are part
// of the CLI contract so scripts, agents, and the fault-injection suite
// can react without parsing error wording. Documented in USERMANUAL
// "Exit codes".
const (
	// exitCodeGeneric is any failure without a more specific class.
	exitCodeGeneric = 1

	// exitCodeHardenPending: `mtix sync harden` has changes to make (dry
	// run) or access remains after --apply (MTIX-95.1); the report was
	// printed. The same code `mtix sync doctor` uses for failed checks, and
	// `mtix verify` for a mismatch or a node it could not check (MTIX-368).
	exitCodeHardenPending = 2

	// exitCodeDiskFull: a write or backup was refused (pre-flight) or
	// failed (ENOSPC) because the volume is out of space (NFR-2.8).
	exitCodeDiskFull = 3

	// exitCodeCorrupted: the database failed an integrity gate
	// (NFR-2.6a); recovery guidance was printed.
	exitCodeCorrupted = 4

	// exitCodeInboxEmpty: `mtix inbox --wait` timed out with no events, so a
	// worker's poll loop can tell "woke with work" (0) from "nothing yet, loop
	// again" without parsing output (FR-19.4). Deliberately NOT 3 — the FR
	// proposed 3, but that is exitCodeDiskFull here, and a storage error must
	// never be mistaken for a merely-empty inbox.
	exitCodeInboxEmpty = 5

	// exitCodeLeaseHeld means another run owns the wake lease or this token is stale.
	exitCodeLeaseHeld = 6

	// exitCodeInboxInterrupted means SIGINT/SIGTERM cleanly stopped an inbox wait.
	exitCodeInboxInterrupted = 7

	// exitCodeClaudeHookWake: `mtix hook claude-session` has an envelope on stderr and
	// wants the Claude harness to wake the session (asyncRewake reads exit 2).
	exitCodeClaudeHookWake = 2

	// exitCodeListenerUnverified: `mtix daemon status|stop --listener` found the
	// daemon lock held by a process that is not a verified listener (MTIX-276).
	exitCodeListenerUnverified = 8

	// exitCodeListenerRespawned: `mtix daemon stop --listener` ended the listener
	// and a live waiter started a new one; end the waiters first (MTIX-276).
	exitCodeListenerRespawned = 9

	// exitCodeListenerNone: `mtix daemon status --listener` found the daemon
	// lock free, so nothing runs (MTIX-276). It is its own code so that an error (outside a
	// project, a lease or lock read failure: exit 1) never looks like "none":
	// a recovery gate requires exactly this code.
	exitCodeListenerNone = 10

	// exitCodeListenerStillRunning: `mtix daemon stop --listener` could not end
	// the listener (timeout, unverified process, or Windows) (MTIX-276).
	exitCodeListenerStillRunning = 11

	// exitCodeListenerDaemonHeld: `mtix daemon status|stop --listener` found
	// the daemon lock held by a daemon that is not a listener (the OS service
	// or a foreground daemon) (MTIX-276). Exit 10 therefore means strictly
	// that the lock is free and nothing runs.
	exitCodeListenerDaemonHeld = 12
)

// exitCodeForError maps an error to its contract exit code.
func exitCodeForError(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, model.ErrDiskFull):
		return exitCodeDiskFull
	case errors.Is(err, model.ErrCorrupted):
		return exitCodeCorrupted
	case errors.Is(err, errLeaseHeld):
		return exitCodeLeaseHeld
	case errors.Is(err, errInboxWaitInterrupted):
		return exitCodeInboxInterrupted
	case errors.Is(err, errInboxWaitEmpty):
		return exitCodeInboxEmpty
	case errors.Is(err, errClaudeHookWake):
		return exitCodeClaudeHookWake
	case errors.Is(err, errListenerUnverified):
		return exitCodeListenerUnverified
	case errors.Is(err, errListenerRespawned):
		return exitCodeListenerRespawned
	case errors.Is(err, errListenerNotRunning):
		return exitCodeListenerNone
	case errors.Is(err, errListenerDaemonHeld):
		return exitCodeListenerDaemonHeld
	case errors.Is(err, errListenerStillRunning):
		return exitCodeListenerStillRunning
	case errors.Is(err, errHardenPending), errors.Is(err, service.ErrDoctorChecksFailed), errors.Is(err, errVerifyNotProven):
		return exitCodeHardenPending
	default:
		return exitCodeGeneric
	}
}
