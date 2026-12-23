// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// TestApply_MoveAsideReaddressesLegacyDelete_RebuildsDecisionIndexInSameTx:
// the pull-apply move-aside re-addresses the pending events of the moved
// task in place on the store's own connection. A legacy delete (no path in its
// payload) changes its effective fact, which invalidates the decision index.
// The same transaction must rebuild it: the connection-local identity cache
// does not change on the store's own commits, so no later write would.
func TestApply_MoveAsideReaddressesLegacyDelete_RebuildsDecisionIndexInSameTx(t *testing.T) {
	fx, _ := unloggedFamily(t)
	// Turn the pending edit of MTIX-1 into a legacy delete that names its task
	// by number only, then let a write settle the index so the move starts clean.
	_, err := fx.raw.Exec(`UPDATE sync_events SET op_type = 'delete', payload = '{}', uid = ''
		WHERE node_id = 'MTIX-1' AND op_type = 'update_field'`)
	require.NoError(t, err)
	require.NoError(t, applyEventsInTx(fx.s, nil))
	mustCreateNode(t, fx.s, "MTIX-3", "")
	require.Zero(t, projectorVersionGap(t, fx))

	create := foreignCreate(t, "MTIX-1", hubUID, "hub's task")
	require.NoError(t, applyEventsInTx(fx.s, []*model.SyncEvent{create}))

	var moved int
	require.NoError(t, fx.raw.QueryRow(`SELECT count(*) FROM sync_events
		WHERE op_type = 'delete' AND node_id <> 'MTIX-1'`).Scan(&moved))
	require.Equal(t, 1, moved, "the legacy delete must have followed the moved task")
	require.Zero(t, projectorVersionGap(t, fx),
		"the index must be rebuilt in the transaction that re-addressed the delete")
}

// TestApply_MoveAsideDecisionRebuildFails_ErrorsAndRollsBack pins the error
// branch of the rebuild inside the move-aside: a failed rebuild must fail the
// apply with the move's own context and roll back the re-addressed delete, never
// be dropped (MTIX-219.6 round 2, F1).
func TestApply_MoveAsideDecisionRebuildFails_ErrorsAndRollsBack(t *testing.T) {
	fx, _ := unloggedFamily(t)
	_, err := fx.raw.Exec(`UPDATE sync_events SET op_type = 'delete', payload = '{}', uid = ''
		WHERE node_id = 'MTIX-1' AND op_type = 'update_field'`)
	require.NoError(t, err)
	require.NoError(t, applyEventsInTx(fx.s, nil))
	mustCreateNode(t, fx.s, "MTIX-3", "")
	require.Zero(t, projectorVersionGap(t, fx))

	// Every rebuild rewrites the meta row; nothing else in this apply inserts it.
	_, err = fx.raw.Exec(`CREATE TRIGGER fail_decision_rebuild BEFORE INSERT ON decision_index_meta
		BEGIN SELECT RAISE(ABORT, 'injected rebuild failure'); END`)
	require.NoError(t, err)

	create := foreignCreate(t, "MTIX-1", hubUID, "hub's task")
	err = applyEventsInTx(fx.s, []*model.SyncEvent{create})
	require.Error(t, err)
	require.ErrorContains(t, err, "settle decision index after move")
	require.ErrorContains(t, err, "injected rebuild failure")

	var moved int
	require.NoError(t, fx.raw.QueryRow(`SELECT count(*) FROM sync_events
		WHERE op_type = 'delete' AND node_id <> 'MTIX-1'`).Scan(&moved))
	require.Zero(t, moved, "the failed move must roll back the re-addressed delete")
	require.Zero(t, projectorVersionGap(t, fx), "the rollback leaves the settled index as it was")
}

// projectorVersionGap is 1 when the decision index is flagged for rebuild.
func projectorVersionGap(t *testing.T, fx *sqlSetup) int {
	t.Helper()
	var gap int
	require.NoError(t, fx.raw.QueryRow(
		`SELECT projector_version <> ? FROM decision_index_meta WHERE id = 1`, sqlite.DecisionProjectorVersionForTest).Scan(&gap))
	return gap
}
