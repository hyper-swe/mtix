// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package relaygate_test

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/relay/keyring"
	"github.com/hyper-swe/mtix/internal/relay/retention"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/relay/tick"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// pruneReader is one reader the publisher's retention input accounts for: its
// id, its directory on the medium, and where its durable read position lives.
type pruneReader struct {
	id  string
	dir string
	src retention.CursorSource
}

// buildPruneInput builds the retention input for one publisher from the real
// medium: its segments with their frame ranges, every reader's acknowledged
// position reconciled from that reader's own durable cursor, and segment ages
// set well outside the retention window except where a test says otherwise.
func buildPruneInput(t *testing.T, segDir, pub string, key []byte, now time.Time, readers ...pruneReader) retention.PruneInput {
	t.Helper()
	files, foreign, err := segment.ListSegments(segDir)
	require.NoError(t, err)
	require.Empty(t, foreign)
	require.Greater(t, len(files), 2, "the publisher must have rotated through several segments")
	in := retention.PruneInput{
		ActiveNo: files[len(files)-1].No,
		Acks:     map[string]retention.Position{}, Now: now,
	}
	for i, f := range files {
		old := now.AddDate(0, 0, -30)
		require.NoError(t, os.Chtimes(f.Path, old, old))
		res, scanErr := segment.ScanFile(f.Path, segment.ScanOptions{
			Sealed: i < len(files)-1, Key: key, ExpectPeerID: pub,
		})
		require.NoError(t, scanErr)
		in.Segments = append(in.Segments, retention.Segment{
			No: f.No, LastRS: res.Header.FirstRS + uint64(len(res.Records)) - 1, ModTime: old,
		})
	}
	for _, r := range readers {
		require.NoError(t, os.MkdirAll(r.dir, 0o700))
		acks, _, ackErr := retention.ReconcileAcks(t.Context(), r.dir, []string{pub}, r.src)
		require.NoError(t, ackErr)
		in.Peers = append(in.Peers, r.id)
		in.Acks[r.id] = acks[pub]
	}
	return in
}

// pruneInputFor is buildPruneInput for publisher 0 of an in-process rig.
func pruneInputFor(t *testing.T, g gateRelay, readers ...int) retention.PruneInput {
	t.Helper()
	var rs []pruneReader
	for _, r := range readers {
		id := g.peers[r].PeerID
		rs = append(rs, pruneReader{id: id, dir: filepath.Join(g.dir, tick.PeersDirName, id), src: g.sql(r)})
	}
	return buildPruneInput(t, g.segDir(0), g.peers[0].PeerID, g.key, g.now(), rs...)
}

func prunable(plan []retention.Verdict) []uint64 {
	var out []uint64
	for _, v := range plan {
		if v.Prunable {
			out = append(out, v.Segment.No)
		}
	}
	return out
}

// pruneRelayMedium is what MTIX-64.10 will do in production and the gate must
// do by hand until then: it asks retention.Plan about the origin's segments,
// given who has read them, and removes the ones Plan says are prunable from the
// shared directory. It returns the segment numbers it removed. The removal is
// this test's own behaviour on its own temp medium (no production code prunes).
func pruneRelayMedium(t *testing.T, origin *cliPeer, relay string, retired []*cliPeer, readers ...*cliPeer) []uint64 {
	t.Helper()
	ring, err := keyring.Load(origin.keys)
	require.NoError(t, err)
	_, key, err := ring.Current()
	require.NoError(t, err)
	var rs []pruneReader
	for _, r := range readers {
		st, openErr := sqlite.New(r.dbPath(), slog.New(slog.DiscardHandler))
		require.NoError(t, openErr)
		// Closed before this returns: no mtix process may run against a store the test holds open.
		defer func() { require.NoError(t, st.Close()) }()
		rs = append(rs, pruneReader{id: r.id, dir: filepath.Join(relay, tick.PeersDirName, r.id), src: st})
	}
	segDir := filepath.Join(relay, tick.PeersDirName, origin.id, tick.SegmentsDirName)
	in := buildPruneInput(t, segDir, origin.id, key, time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC), rs...)
	in.Retired = map[string]bool{}
	for _, p := range retired { // an operator ran retire-peer for a peer that is gone for good
		in.Peers = append(in.Peers, p.id)
		in.Retired[p.id] = true
	}
	gone := prunable(retention.Plan(in))
	for _, no := range gone {
		files, _, listErr := segment.ListSegments(segDir)
		require.NoError(t, listErr)
		for _, f := range files {
			if f.No == no {
				require.NoError(t, os.Remove(f.Path))
			}
		}
	}
	return gone
}

// TestRelayGate_PruneWithLaggingPeer_DoesNotPruneThenCloneBootstrapsFreshAndCorruptedPeers
// is FR-21 §11.6 (MTIX-64.9.2). Prune half: over a real multi-segment medium,
// a reader that has not read the segments blocks pruning of every one of them
// however old (and the verdicts name it), and releases them once it has read
// them. Clone half, through the real CLI and AFTER a prune: the publisher's
// earliest segments are gone from the medium, so a peer joining then and a peer
// whose store was corrupted and rejoins as the documented new peer can only
// converge by starting from the snapshot's stamped positions; both must hold
// the publisher's tasks and event ids, including work published after the
// snapshot was exported.
//
// KNOWN GAP, MTIX-64.10: retention.Plan and the acks writer have no production
// caller yet, so no shipped build prunes. This test pins the rule as a library
// over real medium state and applies its verdicts to its own temp medium; it
// cannot show a binary pruning. When MTIX-64.10 wires pruning, the prune half
// must move to drive the production caller.
func TestRelayGate_PruneWithLaggingPeer_DoesNotPruneThenCloneBootstrapsFreshAndCorruptedPeers(t *testing.T) {
	t.Run("a lagging peer holds every segment until it catches up", func(t *testing.T) {
		g := newGateRelay(t, "0123456789abcdef", "fedcba9876543210", "0f1e2d3c4b5a6978")
		g.peers[0].MaxSegmentBytes = segment.HeaderSize + 1
		g.createNodes(t, 0, 1, 4)
		g.pass(t, 0)
		g.pass(t, 1) // the caught-up reader; the third peer never ticks

		in := pruneInputFor(t, g, 1, 2)
		lagging := g.peers[2].PeerID
		plan := retention.Plan(in)
		require.Empty(t, prunable(plan), "a lagging peer holds the window open however old the segments")
		for _, v := range plan {
			if v.Segment.No != in.ActiveNo {
				require.Contains(t, v.Reason, lagging, "the refusal names who holds the window")
			}
		}

		g.pass(t, 2)
		released := retention.Plan(pruneInputFor(t, g, 1, 2))
		require.Len(t, prunable(released), len(in.Segments)-1, "every sealed segment is releasable once all have read it")
		require.NotContains(t, prunable(released), in.ActiveNo, "the active segment is never pruned")
	})

	t.Run("fresh and post-corruption peers clone to the publisher's tasks after a prune", func(t *testing.T) {
		bin := buildMtix(t)
		origin, relay := startRelay(t, bin)
		origin.must("config", "set", "sync.relay.max_segment_bytes", "1") // every record seals its own segment
		origin.child("second task")
		origin.child("third task")
		origin.tick()

		fresh := joinByClone(t, bin, "fresh", "fedcba9876543210", origin, relay)
		fresh.tick()
		damaged := joinByClone(t, bin, "damaged", "0f1e2d3c4b5a6978", origin, relay)
		damaged.tick()
		require.NoError(t, os.WriteFile(damaged.dbPath(), []byte("not a database, a damaged file"), 0o600))
		require.Error(t, damaged.run("sync", "relay", "tick").Err, "a corrupted store cannot take part in the relay")

		// Recovery is a new project under a NEW peer id, then clone (never the old id).
		origin.must("sync", "relay", "clone", "--export") // the snapshot the recovered peer will start from
		origin.child("fourth task, published after the snapshot")
		origin.tick()
		fresh.tick()
		firstBefore := firstSegmentNo(t, relay, origin)
		gone := pruneRelayMedium(t, origin, relay, []*cliPeer{damaged}, fresh)
		require.NotEmpty(t, gone, "the publisher's early segments are removed once every live reader has read them")
		require.Greater(t, firstSegmentNo(t, relay, origin), firstBefore, "the medium can no longer replay from the start")

		recovered := newCLIPeer(t, bin, "recovered", "a1b2c3d4e5f60718")
		recovered.installKeysFrom(origin)
		recovered.relayDir(relay)
		recovered.must("sync", "relay", "clone")
		recovered.tick()
		fresh.tick()

		want := origin.titles()
		require.Len(t, want, 4)
		require.Equal(t, want, fresh.titles(), "the fresh peer holds the publisher's tasks")
		require.Equal(t, want, recovered.titles(), "the post-corruption peer holds the same tasks, work after the snapshot included")
		require.Equal(t, origin.eventIDs(), fresh.eventIDs(), "the fresh peer holds every event id the publisher does")
		require.Equal(t, origin.eventIDs(), recovered.eventIDs(), "the post-corruption peer holds every event id too")
	})
}

// firstSegmentNo is the lowest segment number the origin still has on the medium.
func firstSegmentNo(t *testing.T, relay string, origin *cliPeer) uint64 {
	t.Helper()
	files, _, err := segment.ListSegments(filepath.Join(relay, tick.PeersDirName, origin.id, tick.SegmentsDirName))
	require.NoError(t, err)
	require.NotEmpty(t, files)
	return files[0].No
}
