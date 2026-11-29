// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package tick_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/relay/keyring"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/relay/tick"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// gapRig is peer A publishing one segment per pass and peer B reading it.
type gapRig struct {
	a      *relayRig
	stackA *tick.Stack
	stackB *tick.Stack
	bStore *sqlite.Store
	cloned *sqlite.Store // the store of the project a test clones into
}

func newGapRig(t *testing.T) *gapRig {
	t.Helper()
	a := newRelay(t, true)
	cfg := a.config()
	cfg.MaxSegmentBytes = 1 // every pass seals its segment
	stackA, err := tick.Open(cfg)
	require.NoError(t, err)

	bStore, err := sqlite.New(filepath.Join(t.TempDir(), "b.db"), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = bStore.Close() })
	ring, err := keyring.Load(a.keysDir)
	require.NoError(t, err)
	epoch, key, err := ring.Current()
	require.NoError(t, err)
	keysB := filepath.Join(t.TempDir(), "keys-b")
	require.NoError(t, keyring.Write(keysB, epoch, key))
	stackB, err := tick.Open(tick.StackConfig{
		Store: bStore, RelayDir: a.relayDir, KeysDir: keysB, PeerID: peerB, Logger: slog.Default(),
	})
	require.NoError(t, err)
	return &gapRig{a: a, stackA: stackA, stackB: stackB, bStore: bStore}
}

func (g *gapRig) segPath(no uint64) string {
	return filepath.Join(g.a.relayDir, tick.PeersDirName, peerA, tick.SegmentsDirName, segment.FileName(no))
}

func (g *gapRig) has(t *testing.T, id string) bool {
	t.Helper()
	_, err := g.bStore.GetNode(context.Background(), id)
	return err == nil
}

// TestRelayGap_RepublishFromHeldRSDoesNotHealAHoleInTheMiddle pins the finding
// behind the RELAY_GAP fix text (MTIX-265): republish re-emits into FRESH
// segments AFTER the existing tail, so a reader stalled on a hole in the middle
// never reaches them. The recovery is restoring the file or re-bootstrapping.
func TestRelayGap_RepublishFromHeldRSDoesNotHealAHoleInTheMiddle(t *testing.T) {
	ctx := context.Background()
	g := newGapRig(t)
	for i := 0; i < 3; i++ {
		g.a.journal(t, 1)
		_, err := g.stackA.Pass(ctx)
		require.NoError(t, err)
	}
	require.NoError(t, os.Remove(g.segPath(2)))

	res, err := g.stackB.Pass(ctx)
	require.NoError(t, err)
	require.Len(t, res.Ingest.Stalls, 1)
	require.Equal(t, "RELAY_GAP", res.Ingest.Stalls[0].Code)
	require.True(t, g.has(t, "PROJ-1"))
	require.False(t, g.has(t, "PROJ-3"))

	// The old guidance: the peer republishes from the rs the reader holds.
	n, err := g.stackA.Publisher.RepublishFrom(ctx, 1)
	require.NoError(t, err)
	require.Positive(t, n)

	again, err := g.stackB.Pass(ctx)
	require.NoError(t, err)
	require.Len(t, again.Ingest.Stalls, 1, "republish does not let the reader past the hole")
	require.Equal(t, "RELAY_GAP", again.Ingest.Stalls[0].Code)
	require.False(t, g.has(t, "PROJ-3"), "the republished events never arrive")
}

// TestRelayGap_ResetPeerDoesNotHealAHoleInTheMiddle: reset-peer bumps the
// publisher epoch and republishes into fresh segments, but they follow the old
// tail, and the reader stops at the hole before reaching them.
func TestRelayGap_ResetPeerDoesNotHealAHoleInTheMiddle(t *testing.T) {
	ctx := context.Background()
	g := newGapRig(t)
	for i := 0; i < 3; i++ {
		g.a.journal(t, 1)
		_, err := g.stackA.Pass(ctx)
		require.NoError(t, err)
	}
	require.NoError(t, os.Remove(g.segPath(2)))
	res, err := g.stackB.Pass(ctx)
	require.NoError(t, err)
	require.Len(t, res.Ingest.Stalls, 1)

	require.NoError(t, g.stackA.Publisher.ResetPeer(ctx, 0, 1))
	_, err = g.stackA.Publisher.PublishPending(ctx)
	require.NoError(t, err)

	again, err := g.stackB.Pass(ctx)
	require.NoError(t, err)
	require.Len(t, again.Ingest.Stalls, 1)
	require.Equal(t, "RELAY_GAP", again.Ingest.Stalls[0].Code)
	require.False(t, g.has(t, "PROJ-3"))
}

// TestRelayGap_RestoringTheSegmentHeals is the recovery the fix text leads with.
func TestRelayGap_RestoringTheSegmentHeals(t *testing.T) {
	ctx := context.Background()
	g := newGapRig(t)
	for i := 0; i < 3; i++ {
		g.a.journal(t, 1)
		_, err := g.stackA.Pass(ctx)
		require.NoError(t, err)
	}
	saved, err := os.ReadFile(g.segPath(2))
	require.NoError(t, err)
	require.NoError(t, os.Remove(g.segPath(2)))
	res, err := g.stackB.Pass(ctx)
	require.NoError(t, err)
	require.Len(t, res.Ingest.Stalls, 1)

	require.NoError(t, os.WriteFile(g.segPath(2), saved, 0o600))
	again, err := g.stackB.Pass(ctx)
	require.NoError(t, err)
	require.Empty(t, again.Ingest.Stalls)
	require.True(t, g.has(t, "PROJ-3"))
}

// TestRelayGap_RepublishDoesNotHealACorruptMiddleSegment is the same finding
// for the corrupt-segment guidance, which names the same republish command.
func TestRelayGap_RepublishDoesNotHealACorruptMiddleSegment(t *testing.T) {
	ctx := context.Background()
	g := newGapRig(t)
	for i := 0; i < 3; i++ {
		g.a.journal(t, 1)
		_, err := g.stackA.Pass(ctx)
		require.NoError(t, err)
	}
	raw, err := os.ReadFile(g.segPath(2))
	require.NoError(t, err)
	copy(raw[0:4], "XXXX")
	require.NoError(t, os.WriteFile(g.segPath(2), raw, 0o600))

	res, err := g.stackB.Pass(ctx)
	require.NoError(t, err)
	require.Len(t, res.Ingest.Stalls, 1)
	require.Equal(t, "RELAY_SEGMENT_CORRUPT", res.Ingest.Stalls[0].Code)

	_, err = g.stackA.Publisher.RepublishFrom(ctx, 1)
	require.NoError(t, err)
	again, err := g.stackB.Pass(ctx)
	require.NoError(t, err)
	require.Len(t, again.Ingest.Stalls, 1, "republish does not clear a corrupt middle segment either")
	require.Equal(t, "RELAY_SEGMENT_CORRUPT", again.Ingest.Stalls[0].Code)
	require.False(t, g.has(t, "PROJ-3"))
}

// corruptMiddleSegment publishes three segments, damages segment 2 in place
// and returns its original bytes after proving B stops with RELAY_SEGMENT_CORRUPT.
func (g *gapRig) corruptMiddleSegment(t *testing.T) []byte {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		g.a.journal(t, 1)
		_, err := g.stackA.Pass(ctx)
		require.NoError(t, err)
	}
	orig, err := os.ReadFile(g.segPath(2))
	require.NoError(t, err)
	bad := append([]byte(nil), orig...)
	copy(bad[0:4], "XXXX")
	require.NoError(t, os.WriteFile(g.segPath(2), bad, 0o600))
	res, err := g.stackB.Pass(ctx)
	require.NoError(t, err)
	require.Len(t, res.Ingest.Stalls, 1)
	require.Equal(t, "RELAY_SEGMENT_CORRUPT", res.Ingest.Stalls[0].Code)
	require.True(t, g.has(t, "PROJ-1"))
	require.False(t, g.has(t, "PROJ-3"))
	return orig
}

// TestRelaySegmentCorrupt_ResetPeerDoesNotHealACorruptMiddleSegment: reset-peer
// writes after the damaged segment, so the reader still stops at it first.
func TestRelaySegmentCorrupt_ResetPeerDoesNotHealACorruptMiddleSegment(t *testing.T) {
	ctx := context.Background()
	g := newGapRig(t)
	g.corruptMiddleSegment(t)

	require.NoError(t, g.stackA.Publisher.ResetPeer(ctx, 0, 1))
	_, err := g.stackA.Publisher.PublishPending(ctx)
	require.NoError(t, err)
	again, err := g.stackB.Pass(ctx)
	require.NoError(t, err)
	require.Len(t, again.Ingest.Stalls, 1)
	require.Equal(t, "RELAY_SEGMENT_CORRUPT", again.Ingest.Stalls[0].Code)
	require.False(t, g.has(t, "PROJ-3"))
}

// TestRelaySegmentCorrupt_RestoringTheOriginalSegmentFileHeals is the recovery
// the RELAY_SEGMENT_CORRUPT fix text leads with (MTIX-265.1): putting the
// original bytes back lets the next poll ingest past the segment.
func TestRelaySegmentCorrupt_RestoringTheOriginalSegmentFileHeals(t *testing.T) {
	ctx := context.Background()
	g := newGapRig(t)
	orig := g.corruptMiddleSegment(t)

	require.NoError(t, os.WriteFile(g.segPath(2), orig, 0o600))
	again, err := g.stackB.Pass(ctx)
	require.NoError(t, err)
	require.Empty(t, again.Ingest.Stalls)
	require.True(t, g.has(t, "PROJ-2"))
	require.True(t, g.has(t, "PROJ-3"), "ingest continues past the restored segment")
}

// TestRelaySegmentCorrupt_RejoinFromASnapshotStallsAtTheDamagedSegment pins
// that re-bootstrapping is NOT a recovery while the damaged file stays on the
// medium (MTIX-265.1): a clone's cursor starts at segment 0, the reader opens
// the damaged file (unlike a missing one) and stops on it again, whichever
// project the snapshot comes from.
func TestRelaySegmentCorrupt_RejoinFromASnapshotStallsAtTheDamagedSegment(t *testing.T) {
	ctx := context.Background()
	g := newGapRig(t)
	for i := 0; i < 3; i++ {
		g.a.journal(t, 1)
		_, err := g.stackA.Pass(ctx)
		require.NoError(t, err)
	}
	stackD, dStore := g.joinPeer(t, peerD)
	_, err := stackD.Pass(ctx) // D reads all three segments before the damage
	require.NoError(t, err)
	require.True(t, g.hasIn(t, dStore, "PROJ-3"))
	raw, err := os.ReadFile(g.segPath(2))
	require.NoError(t, err)
	copy(raw[0:4], "XXXX")
	require.NoError(t, os.WriteFile(g.segPath(2), raw, 0o600))
	res, err := g.stackB.Pass(ctx)
	require.NoError(t, err)
	require.Len(t, res.Ingest.Stalls, 1)

	for _, src := range []struct {
		name  string
		store *sqlite.Store
		by    string
	}{
		{"stalled project", g.bStore, peerB},
		{"publisher", g.a.store, peerA},
		{"project already past the damaged segment", dStore, peerD},
	} {
		t.Run(src.name, func(t *testing.T) {
			g.exportSnapshot(t, src.store, src.by)
			_, pass := g.cloneFresh(t)
			require.Len(t, pass.Ingest.Stalls, 1, "the new project stops at the damaged file again")
			require.Equal(t, peerA, pass.Ingest.Stalls[0].PeerID)
			require.Equal(t, "RELAY_SEGMENT_CORRUPT", pass.Ingest.Stalls[0].Code)
		})
	}
}

// TestRelaySegmentCorrupt_RestoreHealsDamagedRecordsAfterAValidPrefix: the
// damage is inside a later record of a multi-record segment, so the reader
// has applied a prefix of the segment; restoring resumes inside it and every
// record applies exactly once.
func TestRelaySegmentCorrupt_RestoreHealsDamagedRecordsAfterAValidPrefix(t *testing.T) {
	ctx := context.Background()
	g := newGapRig(t)
	g.a.journal(t, 1) // PROJ-1, segment 1
	_, err := g.stackA.Pass(ctx)
	require.NoError(t, err)
	// A publisher with the default segment size keeps three records in one segment.
	big, err := tick.Open(g.a.config())
	require.NoError(t, err)
	g.a.journal(t, 3) // PROJ-2..4, one segment of several records
	_, err = big.Pass(ctx)
	require.NoError(t, err)
	small := g.a.config()
	small.MaxSegmentBytes = 1
	g.stackA, err = tick.Open(small)
	require.NoError(t, err)
	g.a.journal(t, 1) // PROJ-5, segment 3 seals segment 2
	_, err = g.stackA.Pass(ctx)
	require.NoError(t, err)

	// The restarted publishers append to segment 1, so it holds several
	// records and segment 2 follows it (which seals it).
	orig, err := os.ReadFile(g.segPath(1))
	require.NoError(t, err)
	_, err = os.Stat(g.segPath(2))
	require.NoError(t, err)
	bad := append([]byte(nil), orig...)
	bad[len(bad)*2/3] ^= 0xFF // inside a later record, after a valid prefix
	require.NoError(t, os.WriteFile(g.segPath(1), bad, 0o600))
	res, err := g.stackB.Pass(ctx)
	require.NoError(t, err)
	require.Len(t, res.Ingest.Stalls, 1)
	require.Equal(t, "RELAY_SEGMENT_CORRUPT", res.Ingest.Stalls[0].Code)
	require.True(t, g.has(t, "PROJ-1"), "the valid prefix of the segment applied")
	require.False(t, g.has(t, "PROJ-4"), "the records from the damaged one on did not")
	require.False(t, g.has(t, "PROJ-5"))

	require.NoError(t, os.WriteFile(g.segPath(1), orig, 0o600))
	again, err := g.stackB.Pass(ctx)
	require.NoError(t, err)
	require.Empty(t, again.Ingest.Stalls)
	for _, id := range []string{"PROJ-1", "PROJ-2", "PROJ-3", "PROJ-4", "PROJ-5"} {
		require.True(t, g.has(t, id), id)
	}
	idle, err := g.stackB.Pass(ctx)
	require.NoError(t, err)
	require.Empty(t, idle.Ingest.Stalls)
	require.Zero(t, idle.Ingest.Applied, "nothing is applied twice")
}
