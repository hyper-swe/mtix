// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package relaygate_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/ingest"
	"github.com/hyper-swe/mtix/internal/relay/keyring"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/relay/tick"
	"github.com/stretchr/testify/require"
)

const (
	visibilitySeed     = 0x6494
	visibilitySegments = 6
)

// doctorGaps runs the doctor's continuity walk for peer 1 over the shared medium.
func doctorGaps(t *testing.T, g gateRelay) ingest.GapReport {
	t.Helper()
	ring, err := keyring.Load(g.peers[1].KeysDir)
	require.NoError(t, err)
	rep, err := ingest.FindGaps(context.Background(), filepath.Join(g.dir, tick.PeersDirName), g.peers[1].PeerID,
		func(peer string) (ingest.Position, error) {
			pos, curErr := g.sql(1).RelayIngestCursor(t.Context(), peer)
			return ingest.Position{SegmentNo: pos.SegmentNo, RS: pos.RS, PubEpoch: pos.PubEpoch}, curErr
		}, ring)
	require.NoError(t, err)
	return rep
}

// contiguousFrom counts the segments visible without a hole from the first.
func contiguousFrom(visible []bool) int {
	n := 0
	for n < len(visible) && visible[n] {
		n++
	}
	return n
}

// wantNodes is TEST-1..TEST-k.
func wantNodes(k int) []string {
	var out []string
	for i := 1; i <= k; i++ {
		out = append(out, fmt.Sprintf("TEST-%d", i))
	}
	return out
}

// TestRelayGate_DelayedVisibilityAndReorderedListings_NoGapSkipEventualConvergence
// is the FR-21 §11.4 gate (MTIX-64.9.1). A shared medium may show a later
// segment before an earlier one. Every segment is hidden, then revealed one at
// a time in a seeded random order, with a reader pass and the doctor walk after
// each reveal. A hole must stall the reader loudly (RELAY_GAP) and be reported
// by the doctor; nothing past it may be applied; and once the last segment
// appears the reader holds every event exactly once.
func TestRelayGate_DelayedVisibilityAndReorderedListings_NoGapSkipEventualConvergence(t *testing.T) {
	g := newGateRelay(t, publisherID, "fedcba9876543210")
	g.peers[0].MaxSegmentBytes = 1
	g.createNodes(t, 0, 1, visibilitySegments)
	g.pass(t, 0)
	files := g.segments(t, 0)
	require.Len(t, files, visibilitySegments, "one sealed segment per record")
	staging := t.TempDir()
	for _, f := range files {
		require.NoError(t, os.Rename(f.Path, filepath.Join(staging, f.Name)))
	}
	rng := rand.New(rand.NewPCG(visibilitySeed, visibilitySeed))
	order := rng.Perm(visibilitySegments)
	t.Logf("visibility seed %#x, reveal order %v", visibilitySeed, order)
	visible := make([]bool, visibilitySegments)
	newest := -1
	for step, idx := range order {
		require.NoError(t, os.Rename(filepath.Join(staging, files[idx].Name), files[idx].Path))
		visible[idx], newest = true, max(newest, idx)
		res := g.pass(t, 1)
		k := contiguousFrom(visible)
		require.Equal(t, wantNodes(k), g.storedNodes(t, 1, visibilitySegments),
			"step %d (revealed %v): events applied past a hole or lost", step, order[:step+1])
		rep := doctorGaps(t, g)
		if k < newest+1 {
			require.Len(t, rep.Gaps, 1, "step %d: doctor missed the hole", step)
			require.Len(t, res.Ingest.Stalls, 1, "step %d: reader skipped the hole quietly", step)
			require.Equal(t, segment.CodeGap, res.Ingest.Stalls[0].Code, "step %d", step)
			continue
		}
		require.Empty(t, rep.Gaps, "step %d: doctor reported a hole that is not there", step)
		require.Empty(t, res.Ingest.Stalls, "step %d", step)
	}
	g.pass(t, 1)
	require.Equal(t, wantNodes(visibilitySegments), g.storedNodes(t, 1, visibilitySegments))
	rows, distinct := eventCounts(t, g, 1)
	require.Equal(t, visibilitySegments, rows)
	require.Equal(t, rows, distinct, "every event applied exactly once")
}
