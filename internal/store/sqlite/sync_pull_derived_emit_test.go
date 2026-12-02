// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/hyper-swe/mtix/internal/sync/clock"
)

// MTIX-337.6: applying PULLED events must not emit new local events. The hub
// already holds the originating replica's own derived events (an auto-unblock
// is itself a transition_status event), so a replaying replica that derives
// and emits the same effect again queues a duplicate at a stale lamport.

// pendingEventsOf lists the pending local events as "op node lamport" rows.
func pendingEventsOf(t *testing.T, raw *sql.DB) []string {
	t.Helper()
	// Pending (never pushed) local events: every one is a local emit.
	rows, err := raw.Query(`
		SELECT op_type || ' ' || node_id || ' @' || lamport_clock
		  FROM sync_events WHERE sync_status = 'pending' ORDER BY lamport_clock`)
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

// headLamport is the highest lamport among the pulled events.
func headLamport(evs []*model.SyncEvent) int64 {
	var head int64
	for _, e := range evs {
		if e.LamportClock > head {
			head = e.LamportClock
		}
	}
	return head
}

// replicaBlockedPair builds replica A with MTIX-1 blocking MTIX-2, replica B
// that has pulled that state, and returns both with the events B has pulled.
func replicaBlockedPair(t *testing.T) (a, b *replica) {
	t.Helper()
	a = newReplica(t)
	mustCreateNode(t, a.s, "MTIX-1", "")
	mustCreateNode(t, a.s, "MTIX-2", "")
	require.NoError(t, a.s.AddDependency(context.Background(), &model.Dependency{
		FromID: "MTIX-1", ToID: "MTIX-2", DepType: model.DepTypeBlocks, CreatedBy: "pm",
	}))
	require.Equal(t, "blocked", pulledStatusOf(t, a.raw, "MTIX-2"), "precondition: blocked on A")
	b = newReplica(t)
	pullEvents(t, b.s, pushPendingOwnEvents(t, a.raw))
	require.Equal(t, "blocked", pulledStatusOf(t, b.raw, "MTIX-2"), "precondition: blocked on B")
	require.Empty(t, pendingEventsOf(t, b.raw), "precondition: B has emitted nothing")
	return a, b
}

type replica struct {
	s   *sqlite.Store
	raw *sql.DB
}

func (r *replica) store() *sqlite.Store { return r.s }

// newReplica opens one independent replica: its own database and raw handle.
func newReplica(t *testing.T) *replica {
	t.Helper()
	s, raw := mutationTestStore(t)
	return &replica{s: s, raw: raw}
}

func pulledStatusOf(t *testing.T, raw *sql.DB, id string) string {
	t.Helper()
	s, _ := nodeStatusAndClosedAt(t, raw, id)
	return s
}

// TestSyncPull_AppliedUnlinkDepBeforeUnblock_EmitsNoLocalDerivedEvent is the
// box's order: the unlink_dep reaches B before A's own auto-unblock event (the
// hub's order is not A's emit order). The replayed unlink must not derive and
// queue a second unblock.
func TestSyncPull_AppliedUnlinkDepBeforeUnblock_EmitsNoLocalDerivedEvent(t *testing.T) {
	a, b := replicaBlockedPair(t)

	require.NoError(t, a.store().RemoveDependency(context.Background(), "MTIX-1", "MTIX-2", model.DepTypeBlocks))
	natural := pushPendingOwnEvents(t, a.raw)
	var pulled []*model.SyncEvent
	for _, e := range natural { // unlink_dep first, then the rest
		if e.OpType == model.OpUnlinkDep {
			pulled = append(pulled, e)
		}
	}
	for _, e := range natural {
		if e.OpType != model.OpUnlinkDep {
			pulled = append(pulled, e)
		}
	}
	require.Equal(t, 1, countOps(pulled, model.OpUnlinkDep))
	require.GreaterOrEqual(t, countOps(pulled, model.OpTransitionStatus), 1,
		"precondition: A emitted its own auto-unblock event")

	pullEvents(t, b.store(), pulled)

	require.Equal(t, "open", pulledStatusOf(t, b.raw, "MTIX-2"), "X is open on B")
	require.Empty(t, pendingEventsOf(t, b.raw),
		"MTIX-337.6: a pull must queue no local event; the hub already holds A's auto-unblock")
	require.Zero(t, countRows(t, b.raw,
		`SELECT COUNT(*) FROM sync_events WHERE sync_status = 'pending' AND lamport_clock < ?`,
		headLamport(pulled)), "no event created during the pull sits below the pulled head")
}

// TestSyncPull_AppliedUnlinkDep_EmitsNoLocalDerivedEvent is the same flow in
// A's own emit order (auto-unblock, then unlink_dep). It passes on a base
// that derives only when the dependent is still blocked at the unlink.
func TestSyncPull_AppliedUnlinkDep_EmitsNoLocalDerivedEvent(t *testing.T) {
	a, b := replicaBlockedPair(t)

	// A removes the dependency; A's own auto-unblock emits blocked -> open.
	require.NoError(t, a.store().RemoveDependency(context.Background(), "MTIX-1", "MTIX-2", model.DepTypeBlocks))
	pulled := pushPendingOwnEvents(t, a.raw)
	require.GreaterOrEqual(t, countOps(pulled, model.OpTransitionStatus), 1,
		"precondition: A emitted its own auto-unblock event")

	pullEvents(t, b.store(), pulled)

	require.Equal(t, "open", pulledStatusOf(t, b.raw, "MTIX-2"), "X is open on B")
	require.Empty(t, pendingEventsOf(t, b.raw),
		"MTIX-337.6: a pull must queue no local event; the hub already holds A's auto-unblock")
	require.Zero(t, countRows(t, b.raw,
		`SELECT COUNT(*) FROM sync_events WHERE sync_status = 'pending' AND lamport_clock < ?`,
		headLamport(pulled)), "no event created during the pull sits below the pulled head")
}

// resolvedBlockerEvents is what the hub holds once A resolves MTIX-1 to `to`.
// A done or cancelled blocker comes with A's own auto-unblock of MTIX-2. An
// invalidated blocker has no local store path (the state machine makes it
// auto-only), so that case is the bare wire event a prompt-change cascade
// emits; the dependent is still restored by the pulled resolution itself.
func resolvedBlockerEvents(t *testing.T, a *replica, to model.Status) []*model.SyncEvent {
	t.Helper()
	if to == model.StatusInvalidated {
		return []*model.SyncEvent{wireTransition(t, "MTIX-1", model.StatusOpen, to, 100)}
	}
	ctx := context.Background()
	require.NoError(t, a.store().ClaimNode(ctx, "MTIX-1", "agent-a"))
	require.NoError(t, a.store().TransitionStatus(ctx, "MTIX-1", to, "resolved", "agent-a"))
	require.Equal(t, "open", pulledStatusOf(t, a.raw, "MTIX-2"), "precondition: A unblocked MTIX-2")
	return pushPendingOwnEvents(t, a.raw)
}

// wireTransition builds the transition_status event another replica would push.
func wireTransition(t *testing.T, nodeID string, from, to model.Status, lamport int64) *model.SyncEvent {
	t.Helper()
	payload, err := model.EncodePayload(&model.TransitionStatusPayload{From: from, To: to})
	require.NoError(t, err)
	return &model.SyncEvent{
		EventID:           clock.MustNewEventID(),
		ProjectPrefix:     "MTIX",
		NodeID:            nodeID,
		OpType:            model.OpTransitionStatus,
		Payload:           payload,
		WallClockTS:       time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).UnixMilli(),
		LamportClock:      lamport,
		VectorClock:       model.VectorClock{"agent-a": lamport},
		AuthorID:          "agent-a",
		AuthorMachineHash: "0123456789abcdef",
		SyncStatus:        model.SyncStatusApplied,
	}
}

// splitByNode returns the events addressed to nodeID and the others, in order.
func splitByNode(evs []*model.SyncEvent, nodeID string) (own, rest []*model.SyncEvent) {
	for _, e := range evs {
		if e.NodeID == nodeID {
			own = append(own, e)
		} else {
			rest = append(rest, e)
		}
	}
	return own, rest
}

// TestSyncPull_AppliedResolvedBlocker_EmitsNoLocalDerivedEvent pulls the
// resolution ALONE first: the dependent must already be open (the restore
// happens without an emit) before A's own unblock event arrives.
func TestSyncPull_AppliedResolvedBlocker_EmitsNoLocalDerivedEvent(t *testing.T) {
	for _, to := range []model.Status{model.StatusDone, model.StatusCancelled, model.StatusInvalidated} {
		t.Run(string(to), func(t *testing.T) {
			a, b := replicaBlockedPair(t)
			blocker, originUnblock := splitByNode(resolvedBlockerEvents(t, a, to), "MTIX-1")

			pullEvents(t, b.store(), blocker)

			require.Equal(t, string(to), pulledStatusOf(t, b.raw, "MTIX-1"))
			require.Equal(t, "open", pulledStatusOf(t, b.raw, "MTIX-2"),
				"the pulled resolution restores the dependent itself, before any origin unblock")
			require.Empty(t, pendingEventsOf(t, b.raw),
				"MTIX-337.6: a pulled resolution must queue no local auto-unblock event")

			pullEvents(t, b.store(), originUnblock)

			require.Equal(t, "open", pulledStatusOf(t, b.raw, "MTIX-2"))
			require.Empty(t, pendingEventsOf(t, b.raw))
		})
	}
}

func TestSyncPull_AppliedChildDone_RollsUpParentWithoutLocalEvent(t *testing.T) {
	ctx := context.Background()
	a := newReplica(t)
	mustCreateNode(t, a.store(), "MTIX-1", "")
	mustCreateNode(t, a.store(), "MTIX-1.1", "MTIX-1")
	b := newReplica(t)
	pullEvents(t, b.store(), pushPendingOwnEvents(t, a.raw))

	require.NoError(t, a.store().ClaimNode(ctx, "MTIX-1.1", "agent-a"))
	require.NoError(t, a.store().TransitionStatus(ctx, "MTIX-1.1", model.StatusDone, "finished", "agent-a"))
	pulled := pushPendingOwnEvents(t, a.raw)

	pullEvents(t, b.store(), pulled)

	require.Equal(t, "done", pulledStatusOf(t, b.raw, "MTIX-1.1"))
	var progress float64
	require.NoError(t, b.raw.QueryRow(`SELECT progress FROM nodes WHERE id = 'MTIX-1'`).Scan(&progress))
	require.InDelta(t, 1.0, progress, 1e-9, "the pulled done rolls the parent up locally")
	require.Empty(t, pendingEventsOf(t, b.raw), "a rollup is derived state, never a local event")
}

func countOps(evs []*model.SyncEvent, op model.OpType) int {
	n := 0
	for _, e := range evs {
		if e.OpType == op {
			n++
		}
	}
	return n
}
