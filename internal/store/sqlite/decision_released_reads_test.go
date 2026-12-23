// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"database/sql"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
)

// releasedDecisionTables are the A2 tables a 0.5.x-born board has never had.
var releasedDecisionTables = []string{"decision_index_meta", "decision_events", "decision_index", "decision_first_seen",
	"decision_local_meta", "decision_local_writes", "decision_local_proofs", "decision_acks", "decision_ticket_refs"}

// releasedDecisionBoard reopens a board whose decision schema was never installed.
func releasedDecisionBoard(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	s, db := emitTestStore(t)
	for _, trigger := range []string{"decision_delete_removed", "decision_delete_changed", "decision_comment_changed"} {
		_, err := db.Exec("DROP TRIGGER " + trigger)
		require.NoError(t, err)
	}
	for _, table := range releasedDecisionTables {
		_, err := db.Exec("DROP TABLE " + table)
		require.NoError(t, err)
	}
	reopened, err := New(s.dbPath, s.logger)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reopened.Close()) })
	return reopened, db
}

// MTIX-219.43: on a board whose decision tables were never installed, every
// set-shaped decision read is empty, not an error; an id lookup stays
// not-found; and no read installs the schema (that waits for the first write).
func TestDecisionReads_NeverInstalledBoard_AreEmpty(t *testing.T) {
	s, db := releasedDecisionBoard(t)
	ctx := t.Context()
	before := boardRowCounts(t, db)

	ids, err := s.ListDecisionRequestIDs(ctx, "", "", "")
	require.NoError(t, err, "list on a never-installed board")
	require.Empty(t, ids)
	ids, err = s.ListDecisionRequestIDs(ctx, "founder", "agent-a", "merge")
	require.NoError(t, err, "filtered list on a never-installed board")
	require.Empty(t, ids)
	ids, err = s.DecisionIDsByKey(ctx, "agent-a", "ka")
	require.NoError(t, err, "ids by key on a never-installed board")
	require.Empty(t, ids)
	rows, err := s.FindDecisionEventsByKey(ctx, "agent-a", "rk")
	require.NoError(t, err, "events by key on a never-installed board")
	require.Empty(t, rows)
	n, err := s.CountDecisionRequestsSince(ctx, "agent-a", time.Now().Add(-time.Hour))
	require.NoError(t, err, "count on a never-installed board")
	require.Zero(t, n)

	_, err = s.ResolveDecisionRef(ctx, "d-12345678")
	require.ErrorIs(t, err, model.ErrNotFound, "an id lookup still reports not found")
	_, err = s.LoadDecisionJournal(ctx, "d-12345678")
	require.ErrorIs(t, err, model.ErrNotFound)

	var tables int
	require.NoError(t, db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE type='table' AND name LIKE 'decision_%'").Scan(&tables))
	require.Zero(t, tables, "reads install nothing")
	require.Equal(t, before, boardRowCounts(t, db), "reads write nothing (review F5)")
}

// boardRowCounts counts the rows of every table on the board.
func boardRowCounts(t *testing.T, db *sql.DB) map[string]int {
	t.Helper()
	rows, err := db.Query("SELECT name FROM sqlite_schema WHERE type='table' ORDER BY name")
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		names = append(names, name)
	}
	require.NoError(t, rows.Err())
	counts := map[string]int{}
	for _, name := range names {
		var n int
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM "`+name+`"`).Scan(&n))
		counts[name] = n
	}
	return counts
}

// MTIX-219.43 review F1: CatchUpDecisionIndex (a raise's first step) installs
// the schema on a never-installed board and is a no-op once installed.
func TestCatchUpDecisionIndex_NeverInstalledBoard_InstallsOnce(t *testing.T) {
	s, db := releasedDecisionBoard(t)
	ctx := t.Context()
	require.NoError(t, s.CatchUpDecisionIndex(ctx))
	var tables int
	require.NoError(t, db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE type='table' AND name LIKE 'decision_%'").Scan(&tables))
	require.Equal(t, len(releasedDecisionTables), tables, "the raise's install step builds the schema")
	before := boardRowCounts(t, db)
	require.NoError(t, s.CatchUpDecisionIndex(ctx))
	require.Equal(t, before, boardRowCounts(t, db), "installed: nothing to do")
}

// MTIX-219.45: on an installed board, CatchUpDecisionIndex indexes journal rows
// past the scan watermark, and is a no-op once the index is at the tail.
func TestCatchUpDecisionIndex_InstalledBoardWithGap_ScansToTail(t *testing.T) {
	s, db := emitTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC()
	require.NoError(t, s.CreateNode(ctx, &model.Node{ID: "MTIX-1", Project: "MTIX", Title: "t", Status: model.StatusOpen,
		NodeType: model.NodeTypeEpic, Priority: model.PriorityMedium, Weight: 1, CreatedAt: now, UpdatedAt: now, ContentHash: "h"}))
	// Append a journal row with no scan: a copy of the create under a new identity.
	_, err := db.Exec(`CREATE TEMP TABLE gap AS SELECT * FROM sync_events LIMIT 1;
UPDATE temp.gap SET event_id='01GAPGAPGAPGAPGAPGAPGAPGAP';
INSERT INTO sync_events SELECT * FROM temp.gap`)
	require.NoError(t, err)
	tail := func() (watermark, last int64) {
		require.NoError(t, db.QueryRow("SELECT watermark_rowid,(SELECT max(rowid) FROM sync_events) FROM decision_index_meta WHERE id=1").Scan(&watermark, &last))
		return
	}
	w, last := tail()
	require.Less(t, w, last, "the appended row is past the watermark")
	require.NoError(t, s.CatchUpDecisionIndex(ctx))
	w, last = tail()
	require.Equal(t, last, w, "the catch-up scanned to the journal tail")
	before := boardRowCounts(t, db)
	require.NoError(t, s.CatchUpDecisionIndex(ctx))
	require.Equal(t, before, boardRowCounts(t, db), "current: nothing to do")
}
