// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/hyper-swe/mtix/internal/relay/tick"
)

// relayStack is the part of a relay stack one pass needs.
type relayStack interface {
	Pass(ctx context.Context) (tick.Result, error)
}

// runRelayPhase runs one relay pass inside a daemon tick, if a relay is
// configured (FR-21 §6.6).
//
// It sits between the hub pull and hook dispatch, so the order over a
// tick is publish → ingest → dispatch: this peer's work reaches the
// medium, then everyone else's arrives as journal rows, then the ledger
// fires hooks over everything new — including what just came in over a
// folder. That last step needs no knowledge of the relay at all, which
// is the point.
//
// Nothing here can fail a tick: the daemon ignores the returned error, which
// exists for the addressed-send push (MTIX-112.20.2) to record a relay failure.
// A relay problem is transport-degraded
// by construction (§6.2): it is reported, counted, and retried next
// tick, and it must never stop the hub pull or hook dispatch that share
// the pass.
func runRelayPhase(ctx context.Context, stderr io.Writer) error {
	if relayDir() == "" {
		return nil
	}
	open := func() (relayStack, error) {
		opened, openErr := openRelayStack()
		if openErr != nil {
			return nil, openErr
		}
		return opened, nil
	}
	if app.relayOpen != nil {
		open = app.relayOpen // tests inject a stack whose pass fails after it opened
	}
	stack, err := open()
	if err != nil {
		fmt.Fprintf(stderr, "mtix daemon: relay unavailable: %s\n", err)
		return fmt.Errorf("%w: open: %w", errRelayPass, err)
	}
	if opened, ok := stack.(*tick.Stack); ok {
		printRelayMetaFallback(stderr, opened) // FR-21 5.6: loud while relay.json is refused
	}
	res, passErr := stack.Pass(ctx)
	if passErr != nil {
		fmt.Fprintf(stderr, "mtix daemon: relay pass: %s\n", passErr)
	}
	if app.logger != nil && (res.Published > 0 || res.Ingest.Applied > 0) {
		app.logger.Info("relay pass",
			slog.Int("published", res.Published),
			slog.Int("applied", res.Ingest.Applied),
			slog.Int("quarantined", res.Ingest.Quarantined),
			slog.Int("auth_failures", res.Ingest.AuthFailures),
		)
	}
	for _, s := range res.Ingest.Stalls {
		fmt.Fprintf(stderr, "mtix daemon: relay stalled on %s (%s): %s\n  fix: %s\n",
			s.PeerID, s.Code, s.Reason, relayStallRecovery(s.Code))
	}
	// A relay ingest applies foreign events, which set the hub mark.
	if err := reconcileHubMarkMirror(); err != nil {
		fmt.Fprintf(stderr, "mtix daemon: could not mirror the hub-connected mark: %s\n", err)
	}
	if passErr != nil {
		return fmt.Errorf("%w: %w", errRelayPass, passErr)
	}
	// MTIX-112.20.2: a working relay clears a recorded relay failure.
	if err := resolveAddressedPush(app.mtixDir, utcNow, true); err != nil {
		fmt.Fprintf(stderr, "mtix daemon: could not clear the recorded relay failure: %s\n", err)
	}
	return nil
}

// errRelayPass marks a relay publish or open failure (MTIX-112.20.2).
var errRelayPass = errors.New("relay pass failed")

// relayPollDisabled reports whether this peer has declared itself
// tick-only (D-R12). Such a peer converges on its next manual pass; the
// daemon simply has no relay work to do, which is a deployment rather
// than a fault.
func relayPollDisabled() bool {
	return relayConfigInt("sync.relay.poll_interval", 5) == 0
}

// maybeRunRelayPhase runs the relay phase unless this peer is tick-only.
func maybeRunRelayPhase(ctx context.Context, stderr io.Writer) {
	if relayPollDisabled() {
		return
	}
	// runRelayPhase has already reported any error on stderr, and a daemon
	// tick must go on regardless, so the error is only logged.
	if err := runRelayPhase(ctx, stderr); err != nil && app.logger != nil {
		app.logger.Debug("relay pass failed", "error", err)
	}
}
