// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher

import (
	"context"
	"errors"
	"log/slog"
)

// ResetPeer is the operator-gated recovery of FR-21 §5.7: bump the
// publisher epoch, restart relay sequences at a declared base, and
// republish from a safe floor into fresh segments.
//
// Readers accept the transition because every frame carries the epoch
// under its MAC, re-applied history dedupes, and post-restore events
// arrive at a (pub_epoch, rs) nobody has consumed — so nothing is
// silently dropped and nothing is auto-picked.
func (p *Publisher) ResetPeer(ctx context.Context, floorSeq int64, baseRS uint64) error {
	release, lockErr := p.lockStore(ctx, p.waitFor())
	if lockErr != nil {
		return lockErr
	}
	defer release()
	// Read the witness BEFORE mutating anything: a reset that succeeded
	// but could not be attested would re-verify on the next publish,
	// find the pre-reset history absent, and diverge again — making the
	// operator's recovery a no-op. Failing first leaves the peer exactly
	// as it was, still refusing, still recoverable.
	gen, tail, err := p.journalWitness(ctx)
	if err != nil {
		return err
	}
	// The same transaction returns the releasing rows above the floor to held
	// (MTIX-112.17.16.37.2, audit r3 N2), so the republished history frames
	// every creation before the edit that waited for it.
	if err := p.cfg.Journal.ResetRelayPublisher(ctx, floorSeq, baseRS); err != nil {
		return err
	}
	p.diverged = false
	// The medium is deliberately ahead of the journal now, so this
	// attestation is granted rather than derived — bound to the same
	// witness so an ordinary reset afterwards still voids it.
	p.attest(gen, tail)
	p.log.Warn("relay publisher reset after a restore; republishing under a new epoch",
		slog.String("peer", p.cfg.PeerID), slog.Int64("floor", floorSeq), slog.Uint64("base_rs", baseRS))
	return nil
}

// OnCommit returns the post-mutation trigger of FR-21 §6.2 — cheap,
// best-effort, and incapable of failing the mutation that fired it.
//
// The guard is not optional. This handler runs inside the store's
// post-commit callback and its own cursor advance commits, so without
// it that write would re-enter the same handler and recurse until the
// stack gave out. A pass already in flight simply returns: the tick is
// the guarantee, and this trigger is only the fast path.
func (p *Publisher) OnCommit() func() {
	return func() {
		if !p.inFlight.CompareAndSwap(false, true) {
			return
		}
		defer p.inFlight.Store(false)
		release, err := p.lockStore(context.Background(), 0)
		if err != nil {
			// A holder is mid-batch; the tick is the guarantee.
			if !errors.Is(err, ErrPublishBusy) {
				p.log.Warn("relay publish lock unavailable; retrying next tick",
					slog.String("peer", p.cfg.PeerID), slog.Any("error", err))
			}
			return
		}
		defer release()
		// Gated: the owed rows are evaluated only when this pass framed an
		// event of an owed task (the tick is the guarantee).
		if _, err := p.publishLocked(context.Background(), true); err != nil {
			p.log.Warn("relay publish failed; retrying next tick",
				slog.String("peer", p.cfg.PeerID), slog.Any("error", err))
		}
	}
}
