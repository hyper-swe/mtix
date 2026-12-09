// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
)

// SeedDecisionDeleteTestMachineHash avoids host interface enumeration in
// decision delete tests, which exercise the journal with an existing identity.
func SeedDecisionDeleteTestMachineHash(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.ExecContext(t.Context(),
		"UPDATE meta SET value = ? WHERE key = ?", "0123456789abcdef", "meta.sync.machine_hash")
	require.NoError(t, err)
}

// A rename that removes the identity row while no baseline is set must still
// commit: the baseline check treats the missing row as rebuild pending.
func TestRenameTo_UnsetBaseline_MissingIdentityRowCommits(t *testing.T) {
	s, db, dir := reconcileTestStore(t)
	SeedDecisionDeleteTestMachineHash(t, db)
	seedTree(t, s)
	require.NoError(t, s.DeleteNode(t.Context(), "MTIX-2", false, "alice"))
	_, err := db.Exec("UPDATE decision_local_meta SET baseline_at=NULL WHERE id=1")
	require.NoError(t, err)

	_, err = RenameTo(t.Context(), s, dir, "NEW")

	require.NoError(t, err)
	var nodes int
	require.NoError(t, db.QueryRow("SELECT count(*) FROM nodes WHERE id LIKE 'NEW-%'").Scan(&nodes))
	require.NotZero(t, nodes)
}

// A missing metadata row requests a full rebuild under ADR-008 section 3.3.
func TestRenameTo_InvalidatesDecisionIndexAtomically(t *testing.T) {
	for _, fail := range []bool{false, true} {
		s, db, dir := reconcileTestStore(t)
		SeedDecisionDeleteTestMachineHash(t, db)
		seedTree(t, s)
		require.NoError(t, s.DeleteNode(t.Context(), "MTIX-2", false, "alice"))
		require.NoError(t, s.DeleteNode(t.Context(), "MTIX-1.2", false, "alice"))
		_, err := db.Exec(`UPDATE sync_events SET payload='{}' WHERE node_id='MTIX-1.2' AND op_type='delete'`)
		require.NoError(t, err)
		// The store creates the tables on open; row 1 is the live identity row.
		var before int
		require.NoError(t, db.QueryRow("SELECT count(*) FROM decision_index_meta WHERE id=1").Scan(&before))
		require.Equal(t, 1, before)
		if fail {
			_, err = db.Exec("CREATE TRIGGER fail_reindex BEFORE INSERT ON decision_index_meta BEGIN SELECT RAISE(ABORT,'reindex refused'); END")
			require.NoError(t, err)
		}
		_, err = RenameTo(t.Context(), s, dir, "NEW")
		var count int
		require.NoError(t, db.QueryRow("SELECT count(*) FROM decision_index_meta").Scan(&count))
		if fail {
			require.ErrorContains(t, err, "reindex refused")
			require.Equal(t, 1, count)
			require.Contains(t, readNodeIDs(t, db), "MTIX-1")
		} else {
			require.NoError(t, err)
			// The rename rebuilds in its own transaction, restoring identity row 1.
			require.Equal(t, 1, count)
			var version int
			require.NoError(t, db.QueryRow("SELECT projector_version FROM decision_index_meta WHERE id=1").Scan(&version))
			require.Equal(t, decisionProjectorVersion, version)
			var legacy, current string
			require.NoError(t, db.QueryRow("SELECT payload FROM sync_events WHERE node_id='NEW-1.2' AND op_type='delete'").Scan(&legacy))
			require.NoError(t, db.QueryRow("SELECT payload FROM sync_events WHERE node_id='NEW-2' AND op_type='delete'").Scan(&current))
			require.JSONEq(t, "{}", legacy)
			require.JSONEq(t, `{"cascade":false,"path":"MTIX-2"}`, current)
		}
	}
}
