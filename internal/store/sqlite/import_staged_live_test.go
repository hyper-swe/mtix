// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-2.3.2.3.1: the live-store checksum and the dry-run change count read the
// store by indexed queries, one page of rows at a time, and agree with the
// in-memory path on the same fixtures. Written red-first.
package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// liveStore seeds a store with n nodes (every third has a uid), a dependency
// per node, history for each node by uid or id, and orphan history entries.
func liveStore(t *testing.T, n int, history bool) *Store {
	t.Helper()
	ctx := context.Background()
	s := newInternalTestStore(t)
	s.historyExport = func() bool { return history }
	for i := 1; i <= n; i++ {
		node := &model.Node{ID: fmt.Sprintf("LIV-%d", i), Project: "LIV", Seq: i, Title: fmt.Sprintf("task %d", i),
			Status: model.StatusOpen, Priority: model.PriorityMedium, Weight: 1, NodeType: model.NodeTypeEpic,
			ContentHash: "h", CreatedAt: stagedNow(), UpdatedAt: stagedNow()}
		if i%3 == 0 {
			node.UID = fmt.Sprintf("uid-%d", i)
		}
		require.NoError(t, s.CreateNode(ctx, node))
		if i > 1 {
			_, err := s.writeDB.ExecContext(ctx, `INSERT INTO dependencies (from_id, to_id, dep_type, created_at) VALUES (?, ?, 'blocks', ?)`,
				node.ID, fmt.Sprintf("LIV-%d", i-1), "2026-01-01T00:00:00Z")
			require.NoError(t, err)
		}
		key := node.ID
		if node.UID != "" {
			key = node.UID
		}
		addHistoryRow(t, s, fmt.Sprintf("e-%d-b", i), key, "2026-01-02T00:00:00Z")
		addHistoryRow(t, s, fmt.Sprintf("e-%d-a", i), key, "2026-01-01T00:00:00Z")
		// An entry under the id of a node that has a uid names no node: an orphan.
		addHistoryRow(t, s, fmt.Sprintf("o-%d", i), fmt.Sprintf("LIV-%d", i), "2026-01-03T00:00:00Z")
		addHistoryRow(t, s, fmt.Sprintf("g-%d", i), fmt.Sprintf("gone-%03d", i), "2026-01-03T00:00:00Z")
	}
	return s
}

func addHistoryRow(t *testing.T, s *Store, entry, uid, ts string) {
	t.Helper()
	_, err := s.writeDB.ExecContext(context.Background(), `INSERT OR IGNORE INTO task_history
		(entry_id, task_uid, ts, actor, origin, kind, field, old_value, new_value, event_id) VALUES (?, ?, ?, 'a', 'local', 'change', 'title', NULL, '"x"', ?)`,
		entry, uid, ts, "ev-"+entry)
	require.NoError(t, err)
}

func liveChecksum(t *testing.T, s *Store) string {
	t.Helper()
	var sum string
	err := s.WithTx(context.Background(), func(tx *sql.Tx) error {
		var err error
		sum, err = s.storeChecksumTx(context.Background(), tx)
		return err
	})
	require.NoError(t, err)
	return sum
}

// The checksum read from the live store is the checksum Export writes, for a
// store of no nodes, of a few, and of more than one page of each kind of row,
// with history off and on.
func TestStoreChecksum_MatchesExportChecksum(t *testing.T) {
	for _, tc := range []struct {
		name    string
		nodes   int
		history bool
	}{
		{"empty", 0, false}, {"empty with history on", 0, true}, {"one node", 1, false},
		{"three nodes history on", 3, true}, {"history off", 7, false},
		{"several pages", 3*livePageRows + 5, true}, {"several pages history off", 2*livePageRows + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := liveStore(t, tc.nodes, tc.history)
			exp, err := s.Export(context.Background(), "", "")
			require.NoError(t, err)
			assert.Equal(t, exp.Checksum, liveChecksum(t, s))
			if tc.history && tc.nodes > 0 {
				assert.NotEmpty(t, exp.History, "the fixture must carry orphan history")
				assert.NotEmpty(t, exp.Nodes[0].History, "the fixture must carry node history")
			}
		})
	}
}

// The checksum of a store whose text is not valid UTF-8 or holds U+FFFD is still
// Export's (MTIX-107.39).
func TestStoreChecksum_InvalidUTF8TextMatchesExport(t *testing.T) {
	ctx := context.Background()
	s := liveStore(t, 2, true)
	_, err := s.writeDB.ExecContext(ctx, `UPDATE nodes SET title = CAST(x'61ff62' AS TEXT), description = 'a�b' WHERE id = 'LIV-1'`)
	require.NoError(t, err)
	addHistoryRow(t, s, "bad-1", string([]byte{'u', 0xfe}), "2026-01-03T00:00:00Z")
	exp, err := s.Export(ctx, "", "")
	require.NoError(t, err)
	assert.Equal(t, exp.Checksum, liveChecksum(t, s))
}

// storeChecksumTx must not rebuild the board in slices (the memory bound of
// MTIX-2.3.2): it may call none of the readers that return the whole node,
// dependency or history list.
func TestStoreChecksum_BuildsNoBoardSlices(t *testing.T) {
	src, err := os.ReadFile("import_staged_live.go")
	require.NoError(t, err)
	body := regexp.MustCompile(`(?s)func \(s \*Store\) storeChecksumTx\(.*?\n}\n`).FindString(string(src))
	require.NotEmpty(t, body)
	for _, call := range []string{"exportNodes(", "exportDependencies(", "readExportHistory(", "attachHistory(", "sortForChecksum("} {
		assert.NotContains(t, body, call)
	}
}

// DryRunStaged reads the checksum of the store and counts what the import would
// change, from the staged file and the store, with the same zero and non-zero
// answers as the in-memory dry run (countImportChanges).
func TestDryRunStaged_AgreesWithCountImportChanges(t *testing.T) {
	ctx := context.Background()
	type edit func(t *testing.T, s *Store, d *ExportData)
	cases := []struct {
		name  string
		edit  edit
		exact int64 // the in-memory count, where it is a single row
	}{
		{"unchanged", func(*testing.T, *Store, *ExportData) {}, 0},
		{"title edited", func(_ *testing.T, _ *Store, d *ExportData) { d.Nodes[1].Title, d.Nodes[1].ContentHash = "new", "h2" }, -1},
		{"acceptance edited", func(_ *testing.T, _ *Store, d *ExportData) {
			d.Nodes[0].Acceptance, d.Nodes[0].ContentHash = "Done when it lists", "h-acc"
		}, 1},
		{"dependency added", func(_ *testing.T, _ *Store, d *ExportData) {
			d.Dependencies = append(d.Dependencies, exportDep{FromID: "LIV-1", ToID: "LIV-4", DepType: "blocks", CreatedAt: "2026-01-01T00:00:00Z"})
		}, 1},
		{"node added", func(_ *testing.T, _ *Store, d *ExportData) {
			n := stageNode("LIV-50", "fresh")
			n.Project, n.Seq = "LIV", 50
			d.Nodes = append(d.Nodes, n)
		}, -1},
		{"history entry added", func(_ *testing.T, _ *Store, d *ExportData) {
			e := stageHistoryEntry("e-new", taskHistoryKey(&d.Nodes[2]), "ev-new")
			e.Kind, e.Origin = "change", "local"
			d.Nodes[2].History = append(d.Nodes[2].History, e)
		}, -1},
		{"orphan history added", func(_ *testing.T, _ *Store, d *ExportData) {
			e := stageHistoryEntry("o-new", "gone-new", "ev-onew")
			e.Kind, e.Origin = "change", "local"
			d.History = append(d.History, e)
		}, -1},
	}
	for _, mode := range []ImportMode{ImportModeMerge, ImportModeReplace} {
		for _, tc := range cases {
			t.Run(string(mode)+" "+tc.name, func(t *testing.T) {
				s := liveStore(t, 4, true)
				data, err := s.Export(ctx, "", "")
				require.NoError(t, err)
				tc.edit(t, s, data)
				require.NoError(t, RecomputeExportChecksum(data))
				want, wantSum, err := s.countImportChanges(ctx, data, mode, localWrites{}, WorkflowResolution{})
				require.NoError(t, err)
				got, err := s.DryRunStaged(ctx, stageDoc(t, data), mode, 0)
				require.NoError(t, err)
				assert.Equal(t, wantSum, got.StoreChecksum)
				assert.Equal(t, want == 0, got.Changes == 0, "in-memory count %d, staged count %d", want, got.Changes)
				if mode == ImportModeMerge && tc.exact >= 0 {
					assert.Equal(t, tc.exact, got.Changes)
				}
			})
		}
	}
}

// A replace deletes and writes every row, so it counts as a change whenever the
// store or the file holds rows; a merge of the empty file changes nothing.
func TestDryRunStaged_ReplaceDropsLiveOnlyRows(t *testing.T) {
	ctx := context.Background()
	s := liveStore(t, 3, false)
	empty := validFile(t, &ExportData{})
	for mode, wantZero := range map[ImportMode]bool{ImportModeMerge: true, ImportModeReplace: false} {
		want, _, err := s.countImportChanges(ctx, empty, mode, localWrites{}, WorkflowResolution{})
		require.NoError(t, err)
		got, err := s.DryRunStaged(ctx, stageDoc(t, empty), mode, 0)
		require.NoError(t, err)
		assert.Equal(t, wantZero, want == 0)
		assert.Equal(t, wantZero, got.Changes == 0, "mode %s", mode)
	}
}

// The local moves the plan made count as changes, so a file that only renumbers
// local tasks still takes its backup.
func TestDryRunStaged_PlannedLocalMovesCount(t *testing.T) {
	s := liveStore(t, 2, false)
	data, err := s.Export(context.Background(), "", "")
	require.NoError(t, err)
	got, err := s.DryRunStaged(context.Background(), stageDoc(t, data), ImportModeMerge, 3)
	require.NoError(t, err)
	assert.Equal(t, int64(3), got.Changes)
}

// An inbox event the store does not hold is a row the import would add.
func TestDryRunStaged_InboxEventsCount(t *testing.T) {
	s := liveStore(t, 2, false)
	data, err := s.Export(context.Background(), "", "")
	require.NoError(t, err)
	j := &InboxJournal{Version: 1, Events: []inboxJournalEvent{{EventID: "01INBOXEVENT0000000000000A", Project: "LIV", NodeID: "LIV-1",
		Author: "a", Payload: "{}", CreatedAt: "2026-01-01T00:00:00Z"}}}
	j.Checksum, err = inboxJournalChecksum(j)
	require.NoError(t, err)
	data.InboxJournal = j
	got, err := s.DryRunStaged(context.Background(), stageDoc(t, data), ImportModeMerge, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(1), got.Changes)
}

// The dry run leaves the store as it found it.
func TestDryRunStaged_WritesNothing(t *testing.T) {
	ctx := context.Background()
	s := liveStore(t, 3, true)
	before := liveChecksum(t, s)
	data, err := s.Export(ctx, "", "")
	require.NoError(t, err)
	data.Nodes[0].Title = "changed"
	require.NoError(t, RecomputeExportChecksum(data))
	_, err = s.DryRunStaged(ctx, stageDoc(t, data), ImportModeReplace, 0)
	require.NoError(t, err)
	assert.Equal(t, before, liveChecksum(t, s))
	var title string
	require.NoError(t, s.readDB.QueryRowContext(ctx, `SELECT title FROM nodes WHERE id = 'LIV-1'`).Scan(&title))
	assert.Equal(t, "task 1", title)
}

// The memory of the dry run is one page of rows, not the board: a nil staged
// export is refused like the other staged entry points.
func TestDryRunStaged_NilStagedExportIsRejected(t *testing.T) {
	s := newInternalTestStore(t)
	_, err := s.DryRunStaged(context.Background(), nil, ImportModeMerge, 0)
	require.ErrorIs(t, err, model.ErrInvalidInput)
}

// stagedQueryCase is one statement of import_staged_sql.go and the plan it must have.
type stagedQueryCase struct {
	name  string
	sql   string
	args  []any
	scans int    // full scans allowed: a single pass over a table
	uses  string // an index or key the plan must name
	store bool   // runs on the store, not the staging database
}

func stagedQueryCases() []stagedQueryCase {
	return []stagedQueryCase{
		{name: "stagedKeyAddSQL", sql: stagedKeyAddSQL, args: []any{"k"}},
		{name: "stagedKeyHasSQL", sql: stagedKeyHasSQL, args: []any{"k"}, uses: "PRIMARY KEY"},
		{name: "stagedPageSQL", sql: stagedPageSQL, args: []any{int(stageDeps), -1, 8}, uses: "PRIMARY KEY"},
		{name: "liveNodePageSQL", sql: liveNodePageSQL, args: []any{"", 8}, uses: "sqlite_autoindex_nodes_1", store: true},
		{name: "liveNodeByIDSQL", sql: liveNodeByIDSQL, args: []any{"LIV-1"}, uses: "sqlite_autoindex_nodes_1", store: true},
		{name: "liveDepPageSQL", sql: liveDepPageSQL, args: []any{"", "", "", 8}, uses: "sqlite_autoindex_dependencies", store: true},
		{name: "liveDepSQL", sql: liveDepSQL, args: []any{"a", "b", "blocks"}, uses: "sqlite_autoindex_dependencies", store: true},
		{name: "liveHistoryOfSQL", sql: liveHistoryOfSQL, args: []any{"uid"}, uses: "idx_task_history_uid_ts", store: true},
		{name: "liveOrphanPageSQL", sql: liveOrphanPageSQL, args: []any{"", "", "", 8}, store: true},
		{name: "liveHistoryEntrySQL", sql: liveHistoryEntrySQL, args: []any{"entry"}, uses: "sqlite_autoindex_task_history", store: true},
		{name: "liveInboxEventSQL", sql: liveInboxEventSQL, args: []any{"ev"}, uses: "sqlite_autoindex_sync_events", store: true},
		{name: "liveCountNodesSQL", sql: liveCountNodesSQL, scans: 1, store: true},
		{name: "liveCountDepsSQL", sql: liveCountDepsSQL, scans: 1, store: true},
		{name: "liveCountAgentsSQL", sql: liveCountAgentsSQL, scans: 1, store: true},
		{name: "liveCountSessionsSQL", sql: liveCountSessionsSQL, scans: 1, store: true},
		{name: "liveCountSequencesSQL", sql: liveCountSequencesSQL, scans: 1, store: true},
	}
}

func stagedQueryPlan(t *testing.T, db planQuerier, tc stagedQueryCase) []string {
	t.Helper()
	return planQueryPlan(t, db, planQueryCase{name: tc.name, sql: tc.sql, args: tc.args})
}

// Rule 1b: every statement of import_staged_sql.go is served by an index or key.
func TestStagedQueries_UseAnIndex(t *testing.T) {
	s := liveStore(t, 2, true)
	doc := validFile(t, &ExportData{})
	st := stageDoc(t, doc)
	require.NoError(t, st.Validate(context.Background())) // creates the staged key table
	for _, tc := range stagedQueryCases() {
		t.Run(tc.name, func(t *testing.T) {
			db := planQuerier(st.db)
			if tc.store {
				db = s.readDB
			}
			plan := stagedQueryPlan(t, db, tc)
			t.Logf("%s:\n  %s", tc.name, strings.Join(plan, "\n  "))
			assert.LessOrEqual(t, scanLines(plan), tc.scans, "full scans in the plan of %s", tc.name)
			if tc.uses != "" {
				assert.Contains(t, strings.Join(plan, "\n"), tc.uses)
			}
		})
	}
}

// A statement added to import_staged_sql.go must be added to the table above.
func TestStagedQueries_EveryStatementIsPinned(t *testing.T) {
	src, err := os.ReadFile("import_staged_sql.go")
	require.NoError(t, err)
	var declared, pinned []string
	for _, m := range regexp.MustCompile(`(?m)^\t((?:staged|live)[A-Za-z]*SQL)\s+= `).FindAllStringSubmatch(string(src), -1) {
		declared = append(declared, m[1])
	}
	for _, tc := range stagedQueryCases() {
		pinned = append(pinned, tc.name)
	}
	sort.Strings(declared)
	sort.Strings(pinned)
	require.NotEmpty(t, declared)
	assert.Equal(t, declared, pinned)
}

// No statement of the staged checks is built in code (CLAUDE.md SQL Rule 1).
func TestStagedQueries_NoStatementIsBuiltInCode(t *testing.T) {
	call := regexp.MustCompile(`(?:Exec|Query|QueryRow)Context\(\s*([^,]+),\s*([^,)]+)`)
	named := regexp.MustCompile(`^(?:staged|live|stage)[A-Za-z]*SQL$`)
	calls := 0
	for _, name := range []string{"import_staged_validate.go", "import_staged_live.go", "import_staged_count.go"} {
		src, err := os.ReadFile(name)
		require.NoError(t, err)
		for _, m := range call.FindAllStringSubmatch(string(src), -1) {
			if strings.Contains(m[1], "context.Context") {
				continue
			}
			calls++
			arg := strings.TrimSpace(m[2])
			assert.True(t, named.MatchString(arg) || arg == "query", "%s passes %q to the database", name, arg)
		}
		// The two helpers that take a statement are called with named constants.
		for _, h := range regexp.MustCompile(`(?:absent|stagedCount)\(ctx, tx, ([A-Za-z]+)`).FindAllStringSubmatch(string(src), -1) {
			assert.Regexp(t, named, h[1], "%s passes %q to a lookup helper", name, h[1])
		}
		assert.NotContains(t, string(src), "Sprintf(`", name)
	}
	require.GreaterOrEqual(t, calls, 8)
}
