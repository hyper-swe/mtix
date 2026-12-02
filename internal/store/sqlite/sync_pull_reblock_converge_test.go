// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// MTIX-337.6 (review round 1, S1): once a pull no longer emits its own derived
// unblock, the origin's late blocked -> open event can win over a dependent
// that this replica re-blocked locally in the meantime. The dependent has an
// unresolved blocker here, so it must stay blocked, and both replicas must
// end in the same state after they exchange every event.

// blockedStateOf reads "status/previous_status" of a node.
func blockedStateOf(t *testing.T, raw *sql.DB, id string) string {
	t.Helper()
	var status string
	var prev sql.NullString
	// The node's status pair; previous_status is what a later unblock restores.
	require.NoError(t, raw.QueryRow(
		`SELECT status, previous_status FROM nodes WHERE id = ?`, id).Scan(&status, &prev))
	return status + "/" + prev.String
}

// dependencyRowsOf lists the replica's dependency edges as "from>to type".
func dependencyRowsOf(t *testing.T, raw *sql.DB) []string {
	t.Helper()
	// Every edge, in a fixed order, to compare the two replicas.
	rows, err := raw.Query(`SELECT from_id || '>' || to_id || ' ' || dep_type FROM dependencies ORDER BY 1`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var r string
		require.NoError(t, rows.Scan(&r))
		out = append(out, r)
	}
	require.NoError(t, rows.Err())
	return out
}

// exchangeAll plays the rest of a sync: B pushes what it holds pending and A
// pulls it, then A pushes what it holds pending and B pulls it.
func exchangeAll(t *testing.T, a, b *replica) {
	t.Helper()
	for _, dir := range [][2]*replica{{b, a}, {a, b}} {
		from, to := dir[0], dir[1]
		if len(pendingEventsOf(t, from.raw)) > 0 {
			pullEvents(t, to.store(), pushPendingOwnEvents(t, from.raw))
		}
	}
}

// requireConverged asserts both replicas hold the same state for the node and
// the same edges, nothing is pending on either, and the node is blocked.
func requireConverged(t *testing.T, a, b *replica, id string) {
	t.Helper()
	require.Equal(t, blockedStateOf(t, a.raw, id), blockedStateOf(t, b.raw, id),
		"the replicas converge on the dependent's status and previous_status")
	require.Equal(t, "blocked", pulledStatusOf(t, b.raw, id), "it has an unresolved blocker on both")
	require.Equal(t, dependencyRowsOf(t, a.raw), dependencyRowsOf(t, b.raw))
	require.Empty(t, pendingEventsOf(t, a.raw), "no pending local event is left on A")
	require.Empty(t, pendingEventsOf(t, b.raw), "no pending local event is left on B")
}

// reblock re-adds the MTIX-1 blocks MTIX-2 edge on B (MTIX-1 is still open).
func reblock(t *testing.T, b *replica) {
	t.Helper()
	require.NoError(t, b.store().AddDependency(context.Background(), &model.Dependency{
		FromID: "MTIX-1", ToID: "MTIX-2", DepType: model.DepTypeBlocks, CreatedBy: "pm-b",
	}))
	require.Equal(t, "blocked", pulledStatusOf(t, b.raw, "MTIX-2"), "precondition: re-blocked on B")
}

// TestSyncPull_LocalReblockBetweenUnlinkAndOriginUnblock_StaysBlockedAndConverges
// is the reviewer's probe: B pulls A's unlink_dep, re-blocks MTIX-2 locally,
// and only then does A's own blocked -> open event arrive.
func TestSyncPull_LocalReblockBetweenUnlinkAndOriginUnblock_StaysBlockedAndConverges(t *testing.T) {
	ctx := context.Background()
	a, b := replicaBlockedPair(t)
	require.NoError(t, a.store().RemoveDependency(ctx, "MTIX-1", "MTIX-2", model.DepTypeBlocks))
	natural := pushPendingOwnEvents(t, a.raw)
	var unlink, rest []*model.SyncEvent
	for _, e := range natural {
		if e.OpType == model.OpUnlinkDep {
			unlink = append(unlink, e)
		} else {
			rest = append(rest, e)
		}
	}

	pullEvents(t, b.store(), unlink)
	require.Equal(t, "open", pulledStatusOf(t, b.raw, "MTIX-2"))
	reblock(t, b)
	pullEvents(t, b.store(), rest)

	require.Equal(t, "blocked", pulledStatusOf(t, b.raw, "MTIX-2"), "B holds an unresolved blocker on MTIX-2")
	exchangeAll(t, a, b)
	require.Equal(t, "blocked", pulledStatusOf(t, a.raw, "MTIX-2"), "A applies B's link_dep and blocks it too")
	requireConverged(t, a, b, "MTIX-2")
}

// TestSyncPull_UnlinkDepInterleavings_ReplicasConverge runs every order in
// which B can see A's unlink_dep, A's own unblock and its own re-block, then
// lets the replicas exchange all events.
func TestSyncPull_UnlinkDepInterleavings_ReplicasConverge(t *testing.T) {
	cases := []struct {
		name  string
		steps func(t *testing.T, b *replica, unlink, unblock []*model.SyncEvent)
	}{
		{"unlink, re-block, origin unblock", func(t *testing.T, b *replica, unlink, unblock []*model.SyncEvent) {
			pullEvents(t, b.store(), unlink)
			reblock(t, b)
			pullEvents(t, b.store(), unblock)
		}},
		{"unlink, origin unblock, re-block", func(t *testing.T, b *replica, unlink, unblock []*model.SyncEvent) {
			pullEvents(t, b.store(), unlink)
			pullEvents(t, b.store(), unblock)
			reblock(t, b)
		}},
		{"origin unblock, unlink, re-block", func(t *testing.T, b *replica, unlink, unblock []*model.SyncEvent) {
			pullEvents(t, b.store(), unblock)
			pullEvents(t, b.store(), unlink)
			reblock(t, b)
		}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			a, b := replicaBlockedPair(t)
			require.NoError(t, a.store().RemoveDependency(context.Background(), "MTIX-1", "MTIX-2", model.DepTypeBlocks))
			var unlink, unblock []*model.SyncEvent
			for _, e := range pushPendingOwnEvents(t, a.raw) {
				if e.OpType == model.OpUnlinkDep {
					unlink = append(unlink, e)
				} else {
					unblock = append(unblock, e)
				}
			}

			tt.steps(t, b, unlink, unblock)
			exchangeAll(t, a, b)

			requireConverged(t, a, b, "MTIX-2")
		})
	}
}

// TestSyncPull_BlockerDoneThenNewLocalBlocker_ReplicasConverge is the same
// race on the resolved-blocker path: B pulls A's resolution of MTIX-1 (the
// dependent is restored), blocks MTIX-2 behind a NEW local blocker MTIX-3,
// and only then does A's own unblock of MTIX-2 arrive.
func TestSyncPull_BlockerDoneThenNewLocalBlocker_ReplicasConverge(t *testing.T) {
	ctx := context.Background()
	a, b := replicaBlockedPair(t)
	require.NoError(t, a.store().ClaimNode(ctx, "MTIX-1", "agent-a"))
	require.NoError(t, a.store().TransitionStatus(ctx, "MTIX-1", model.StatusDone, "finished", "agent-a"))
	blocker, originUnblock := splitByNode(pushPendingOwnEvents(t, a.raw), "MTIX-1")
	require.NotEmpty(t, originUnblock, "precondition: A emitted its own unblock of MTIX-2")

	pullEvents(t, b.store(), blocker)
	require.Equal(t, "open", pulledStatusOf(t, b.raw, "MTIX-2"))
	mustCreateNode(t, b.store(), "MTIX-3", "")
	require.NoError(t, b.store().AddDependency(ctx, &model.Dependency{
		FromID: "MTIX-3", ToID: "MTIX-2", DepType: model.DepTypeBlocks, CreatedBy: "pm-b",
	}))
	require.Equal(t, "blocked", pulledStatusOf(t, b.raw, "MTIX-2"), "precondition: blocked behind MTIX-3")
	pullEvents(t, b.store(), originUnblock)

	require.Equal(t, "blocked", pulledStatusOf(t, b.raw, "MTIX-2"), "MTIX-3 is unresolved on B")
	exchangeAll(t, a, b)
	requireConverged(t, a, b, "MTIX-2")
}
