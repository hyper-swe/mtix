// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package relaygate_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/relay/tick"
	"github.com/stretchr/testify/require"
)

const prefixStreamNodes = 3

// publishedStream publishes TEST-1..3 as one segment from peer 0. When sealed
// is true a fourth event is published after rotation, so the first segment is
// no longer the newest and a short read of it cannot be a writer in progress.
func publishedStream(t *testing.T, sealed bool) (gateRelay, segment.File, []byte) {
	t.Helper()
	g := newGateRelay(t, publisherID, "fedcba9876543210")
	g.createNodes(t, 0, 1, prefixStreamNodes)
	g.pass(t, 0)
	if sealed {
		g.peers[0].MaxSegmentBytes = 1
		g.createNodes(t, 0, prefixStreamNodes+1, prefixStreamNodes+1)
		g.pass(t, 0)
		require.GreaterOrEqual(t, len(g.segments(t, 0)), 2, "the first segment must be sealed")
	}
	files := g.segments(t, 0)
	full, err := os.ReadFile(files[0].Path)
	require.NoError(t, err)
	return g, files[0], full
}

// cleanPrefix returns how many nodes the reader holds and fails when they are
// not exactly TEST-1..k in order, which is what a clean prefix means.
func cleanPrefix(t *testing.T, g gateRelay, cut int) int {
	t.Helper()
	have := g.storedNodes(t, 1, prefixStreamNodes+1)
	for i, id := range have {
		require.Equal(t, fmt.Sprintf("TEST-%d", i+1), id, "byte prefix %d is not a clean prefix", cut)
	}
	return len(have)
}

// TestRelayGate_EveryBytePrefixOfGeneratedStream_CleanPrefixOrLoudStall is the
// FR-21 §11.3 gate (MTIX-64.9.1). The first segment of a generated stream is cut
// at EVERY byte offset and ingested into a real store. The store must hold a
// clean, never-shrinking prefix of the events after each cut. An unsealed
// (newest) segment may wait silently for its writer. A sealed one must stall
// with a named code, and must not let a later segment through.
func TestRelayGate_EveryBytePrefixOfGeneratedStream_CleanPrefixOrLoudStall(t *testing.T) {
	for _, mode := range []string{"active", "sealed"} {
		t.Run(mode, func(t *testing.T) {
			g, file, full := publishedStream(t, mode == "sealed")
			stack, err := tick.Open(g.peers[1])
			require.NoError(t, err)
			held := 0
			for cut := 0; cut < len(full); cut++ {
				require.NoError(t, os.WriteFile(file.Path, full[:cut], 0o600))
				res, err := tick.Run(t.Context(), nil, stack.Ingestor)
				require.NoError(t, err, "byte prefix %d", cut)
				now := cleanPrefix(t, g, cut)
				require.GreaterOrEqual(t, now, held, "byte prefix %d shrank the store", cut)
				require.LessOrEqual(t, now, prefixStreamNodes, "byte prefix %d applied past the cut", cut)
				held = now
				if mode == "active" {
					for _, stall := range res.Ingest.Stalls {
						require.Empty(t, stall.Code, "byte prefix %d of the active segment stalled instead of waiting", cut)
					}
				}
				if mode == "sealed" {
					require.NotEmpty(t, res.Ingest.Stalls, "byte prefix %d of a sealed segment went quiet", cut)
					require.NotEmpty(t, res.Ingest.Stalls[0].Code, "byte prefix %d stall is unnamed", cut)
				}
			}
			require.NoError(t, os.WriteFile(file.Path, full, 0o600))
			res, err := tick.Run(t.Context(), nil, stack.Ingestor)
			require.NoError(t, err)
			require.Empty(t, res.Ingest.Stalls)
			want := prefixStreamNodes
			if mode == "sealed" {
				want++
			}
			require.Equal(t, want, cleanPrefix(t, g, len(full)))
		})
	}
}
