// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package lifecycle

import (
	"fmt"

	"github.com/hyper-swe/mtix/internal/relay/metadata"
	"github.com/hyper-swe/mtix/internal/relay/peerid"
)

// RetirePeer drops a peer from every prune quorum (FR-21 §6.7).
//
// Without retirement a peer that vanished forever never acks, and its
// silence stalls pruning permanently — the relay grows without bound
// because of a machine nobody has seen in months. Retirement is the
// cure, and it is operator-only on purpose: no computation can tell a
// decommissioned laptop from one whose owner is on leave, and only one
// of those should stop holding history.
//
// It is idempotent. Retiring an already-retired peer is a no-op rather
// than an error, so an operator re-running the command after an
// interrupted session is not punished for it.
//
// prior is this peer's verified copy (MTIX-291.1, FR-21 5.6), read by the
// caller under relay-verified.lock. When non-nil the medium record must be
// a legal successor of it before anything is written. The record now on the
// medium is returned, also on the idempotent no-op branch, so the caller
// can save it as the new copy.
func RetirePeer(relayDir, peerID string, prior *metadata.Relay) (*metadata.Relay, error) {
	if !peerid.Valid(peerID) {
		return nil, fmt.Errorf("retire peer: peer id %q is malformed", peerID)
	}
	doc, err := readChecked(relayDir, prior)
	if err != nil {
		return nil, err
	}
	for _, p := range doc.RetiredPeers {
		if p == peerID {
			return doc, nil
		}
	}
	doc.RetiredPeers = append(doc.RetiredPeers, peerID)
	if err := metadata.Rewrite(relayDir, doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// RejoinPeer clears a peer's retirement (FR-21 §6.7).
//
// A retired peer that returns finds its watermark below the prune floor
// and re-enters through bootstrap; that path calls this so the peer
// counts in the quorum again. Without it a peer could be retired once
// and then hold nothing forever — publishing real work while every
// writer ignored its acks and pruned history it still needed.
//
// Idempotent: rejoining a peer that was never retired is a no-op. prior
// and the returned record behave as for RetirePeer.
func RejoinPeer(relayDir, peerID string, prior *metadata.Relay) (*metadata.Relay, error) {
	if !peerid.Valid(peerID) {
		return nil, fmt.Errorf("rejoin peer: peer id %q is malformed", peerID)
	}
	doc, err := readChecked(relayDir, prior)
	if err != nil {
		return nil, err
	}
	kept := make([]string, 0, len(doc.RetiredPeers))
	for _, p := range doc.RetiredPeers {
		if p != peerID {
			kept = append(kept, p)
		}
	}
	if len(kept) == len(doc.RetiredPeers) {
		return doc, nil
	}
	doc.RetiredPeers = kept
	if err := metadata.Rewrite(relayDir, doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// readChecked reads the medium record and, when prior is set, refuses a
// record that is not a legal successor of it.
func readChecked(relayDir string, prior *metadata.Relay) (*metadata.Relay, error) {
	doc, err := metadata.Read(relayDir)
	if err != nil {
		return nil, err
	}
	if prior != nil {
		if err := prior.CheckSuccessor(doc); err != nil {
			return nil, err
		}
	}
	return doc, nil
}

// RetiredSet renders a relay's retirement roster in the shape the
// pruner consumes.
func RetiredSet(doc *metadata.Relay) map[string]bool {
	if doc == nil {
		return map[string]bool{}
	}
	out := make(map[string]bool, len(doc.RetiredPeers))
	for _, p := range doc.RetiredPeers {
		out[p] = true
	}
	return out
}
