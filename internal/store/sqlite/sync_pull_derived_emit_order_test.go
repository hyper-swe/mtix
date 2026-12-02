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

// MTIX-337.6: ordering, local-path and lamport pins for the "a pull emits no
// derived event" rule (sync_pull_derived_emit_test.go holds the red-first
// cases).

// eventIDsOf lists every sync_events id on the replica.
func eventIDsOf(t *testing.T, raw *sql.DB) map[string]bool {
	t.Helper()
	// All event ids, pushed or pending, to tell a pull's own rows from new ones.
	rows, err := raw.Query(`SELECT event_id FROM sync_events`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		require.NoError(t, rows.Scan(&id))
		out[id] = true
	}
	require.NoError(t, rows.Err())
	return out
}

// locallyCreatedDuringPull returns the "op node @lamport" rows that exist now
// but were neither present before the pull nor carried by it.
func locallyCreatedDuringPull(t *testing.T, raw *sql.DB, before map[string]bool, pulled []*model.SyncEvent) []string {
	t.Helper()
	carried := map[string]bool{}
	for _, e := range pulled {
		carried[e.EventID] = true
	}
	// Every row, so a derived event under any status or author is seen.
	rows, err := raw.Query(`SELECT event_id, op_type || ' ' || node_id || ' @' || lamport_clock FROM sync_events`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id, desc string
		require.NoError(t, rows.Scan(&id, &desc))
		if !before[id] && !carried[id] {
			out = append(out, desc)
		}
	}
	require.NoError(t, rows.Err())
	return out
}

func conflictAndQuarantineRows(t *testing.T, raw *sql.DB) int {
	t.Helper()
	return countConflictRows(t, raw) + countRows(t, raw, `SELECT COUNT(*) FROM sync_quarantine`)
}

// TestSyncPull_UnlinkDepThenOriginUnblock_AppliesCleanly pins the ordering
// the fix creates: the pulled unlink_dep restores MTIX-2 to open first, so
// A's own blocked -> open event then arrives with the local state already
// open. It must apply with no conflict, no quarantine and no pending event.
func TestSyncPull_UnlinkDepThenOriginUnblock_AppliesCleanly(t *testing.T) {
	a, b := replicaBlockedPair(t)
	require.NoError(t, a.store().RemoveDependency(context.Background(), "MTIX-1", "MTIX-2", model.DepTypeBlocks))
	natural := pushPendingOwnEvents(t, a.raw)
	var unlink, rest []*model.SyncEvent
	for _, e := range natural {
		if e.OpType == model.OpUnlinkDep {
			unlink = append(unlink, e)
		} else {
			rest = append(rest, e)
		}
	}
	before := eventIDsOf(t, b.raw)

	pullEvents(t, b.store(), unlink)
	require.Equal(t, "open", pulledStatusOf(t, b.raw, "MTIX-2"), "the unlink alone restores the dependent")
	pullEvents(t, b.store(), rest) // A's own blocked -> open arrives afterwards

	require.Equal(t, "open", pulledStatusOf(t, b.raw, "MTIX-2"))
	require.Zero(t, conflictAndQuarantineRows(t, b.raw), "the late unblock is neither a conflict nor quarantined")
	require.Empty(t, pendingEventsOf(t, b.raw))
	require.Empty(t, locallyCreatedDuringPull(t, b.raw, before, natural),
		"no event created during the pull sits below, or anywhere near, the pulled head")
}

// TestSyncPull_ResolvedBlockerThenOriginUnblock_AppliesCleanly: the pulled
// resolution restores the dependent, then A's own unblock event applies over
// the already-open dependent.
func TestSyncPull_ResolvedBlockerThenOriginUnblock_AppliesCleanly(t *testing.T) {
	for _, to := range []model.Status{model.StatusDone, model.StatusCancelled} {
		t.Run(string(to), func(t *testing.T) {
			ctx := context.Background()
			a, b := replicaBlockedPair(t)
			require.NoError(t, a.store().ClaimNode(ctx, "MTIX-1", "agent-a"))
			require.NoError(t, a.store().TransitionStatus(ctx, "MTIX-1", to, "resolved", "agent-a"))
			pulled := pushPendingOwnEvents(t, a.raw)
			require.GreaterOrEqual(t, countOps(pulled, model.OpTransitionStatus), 2,
				"precondition: the resolution and A's own auto-unblock")
			before := eventIDsOf(t, b.raw)
			blocker, originUnblock := splitByNode(pulled, "MTIX-1")

			pullEvents(t, b.store(), blocker)
			require.Equal(t, "open", pulledStatusOf(t, b.raw, "MTIX-2"),
				"the resolution alone restores the dependent, before A's own unblock arrives")
			require.Empty(t, pendingEventsOf(t, b.raw))
			pullEvents(t, b.store(), originUnblock)

			require.Equal(t, "open", pulledStatusOf(t, b.raw, "MTIX-2"))
			require.Zero(t, conflictAndQuarantineRows(t, b.raw))
			require.Empty(t, pendingEventsOf(t, b.raw))
			require.Empty(t, locallyCreatedDuringPull(t, b.raw, before, pulled),
				"no event is created while applying a pull, so none sits below the pulled head")
		})
	}
}

// TestSyncLocal_RemoveDependency_StillEmitsUnblock pins the local path: a
// local dependency removal still emits its blocked -> open transition.
func TestSyncLocal_RemoveDependency_StillEmitsUnblock(t *testing.T) {
	ctx := context.Background()
	s, raw := mutationTestStore(t)
	mustCreateNode(t, s, "MTIX-1", "")
	mustCreateNode(t, s, "MTIX-2", "")
	require.NoError(t, s.AddDependency(ctx, &model.Dependency{
		FromID: "MTIX-1", ToID: "MTIX-2", DepType: model.DepTypeBlocks, CreatedBy: "pm",
	}))
	require.Equal(t, "blocked", pulledStatusOf(t, raw, "MTIX-2"))

	require.NoError(t, s.RemoveDependency(ctx, "MTIX-1", "MTIX-2", model.DepTypeBlocks))

	require.Equal(t, "open", pulledStatusOf(t, raw, "MTIX-2"))
	require.Equal(t, 1, countRows(t, raw, `SELECT COUNT(*) FROM sync_events
		WHERE sync_status = 'pending' AND op_type = 'transition_status' AND node_id = 'MTIX-2'`),
		"a local removal emits exactly one unblock transition")
}

// TestSyncLocal_BlockerDone_StillEmitsUnblock pins the local path: a local
// blocker completion still emits the dependent's blocked -> open transition.
func TestSyncLocal_BlockerDone_StillEmitsUnblock(t *testing.T) {
	ctx := context.Background()
	s, raw := mutationTestStore(t)
	mustCreateNode(t, s, "MTIX-1", "")
	mustCreateNode(t, s, "MTIX-2", "")
	require.NoError(t, s.AddDependency(ctx, &model.Dependency{
		FromID: "MTIX-1", ToID: "MTIX-2", DepType: model.DepTypeBlocks, CreatedBy: "pm",
	}))
	require.NoError(t, s.ClaimNode(ctx, "MTIX-1", "agent-a"))

	require.NoError(t, s.TransitionStatus(ctx, "MTIX-1", model.StatusDone, "finished", "agent-a"))

	require.Equal(t, "open", pulledStatusOf(t, raw, "MTIX-2"))
	require.Equal(t, 1, countRows(t, raw, `SELECT COUNT(*) FROM sync_events
		WHERE sync_status = 'pending' AND op_type = 'transition_status' AND node_id = 'MTIX-2'`),
		"a local completion emits exactly one unblock transition")
}
