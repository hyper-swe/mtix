// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// journalRow reads one sync_events row as its column names and values.
func journalRow(t *testing.T, path, eventID string) ([]string, []any) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	rows, err := db.Query("SELECT * FROM sync_events WHERE event_id=?", eventID)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	require.NoError(t, err)
	require.True(t, rows.Next(), "the peer journal holds the request")
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	require.NoError(t, rows.Scan(ptrs...))
	require.NoError(t, rows.Err())
	return cols, vals
}

// MTIX-219.45 review F1: a journal row the board's own writer committed with
// no scan (no write path does so today; this pins the guard) leaves the
// writer's cached probe "current", so maintenance before the next write does
// not scan it. CatchUpDecisionIndex still indexes it. The seed is on the same
// Store: a second connection would move data_version and let maintenance do
// the work, which would hide a catch-up that relies on the cache.
func TestCatchUpDecisionIndex_SameStoreUnscannedAppend_IsIndexed(t *testing.T) {
	ctx := t.Context()
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")

	// A peer copy of the board raises the request.
	peerPath := filepath.Join(t.TempDir(), "peer.db")
	_, err := db.Exec("VACUUM INTO ?", peerPath)
	require.NoError(t, err)
	peer, err := sqlite.New(peerPath, slog.Default())
	require.NoError(t, err)
	id := raiseDecisionAs(t, peer, "MTIX-1", "agent-a", "user-1", "gap", "")
	require.NoError(t, peer.Close())
	cols, vals := journalRow(t, peerPath, id)

	// The board's own writer appends it, with no scan.
	insert := "INSERT INTO sync_events(" + strings.Join(cols, ",") + ") VALUES(?" + strings.Repeat(",?", len(cols)-1) + ")"
	require.NoError(t, s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, insert, vals...); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE sync_events SET sync_status='applied' WHERE event_id=?", id)
		return err
	}))
	indexed := func() bool {
		var ok bool
		require.NoError(t, db.QueryRow("SELECT EXISTS(SELECT 1 FROM decision_events WHERE event_id=?)", id).Scan(&ok))
		return ok
	}
	require.False(t, indexed(), "the writer's own append left the request unindexed")

	require.NoError(t, s.CatchUpDecisionIndex(ctx))
	require.True(t, indexed(), "the catch-up indexed the request")
}
