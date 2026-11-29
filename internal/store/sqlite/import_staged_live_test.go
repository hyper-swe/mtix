// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-2.3.2.3.1: the live-store checksum and the dry-run change count read the
// store by indexed queries, one page of rows at a time, and agree with the
// in-memory path on the same fixtures. Written red-first.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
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

// allowDuplicateUIDs turns the store's unique uid index into the plain index
// that ensureUniqueUIDIndex keeps for a store that already holds duplicate uids
// (a supported, degraded state), so the test can write them.
func allowDuplicateUIDs(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	_, err := s.writeDB.ExecContext(ctx, `DROP INDEX IF EXISTS idx_nodes_uid`)
	require.NoError(t, err)
	_, err = s.writeDB.ExecContext(ctx, plainUIDIndexDDL)
	require.NoError(t, err)
}

func setUID(t *testing.T, s *Store, id, uid string) {
	t.Helper()
	_, err := s.writeDB.ExecContext(context.Background(), `UPDATE nodes SET uid = ? WHERE id = ?`, uid, id)
	require.NoError(t, err)
}

// clearUID gives the node no uid (NULL): its history key is then its id.
func clearUID(t *testing.T, s *Store, id string) {
	t.Helper()
	_, err := s.writeDB.ExecContext(context.Background(), `UPDATE nodes SET uid = NULL WHERE id = ?`, id)
	require.NoError(t, err)
}

// addDepTies gives every dependency of liveStore a second type, and the first
// pair in key order a third, so that pairs of one (from, to) have two or three
// types and a page of livePageRows dependencies ends inside a pair.
func addDepTies(t *testing.T, s *Store, nodes int) {
	t.Helper()
	for i := 2; i <= nodes; i++ {
		_, err := s.writeDB.ExecContext(context.Background(),
			`INSERT INTO dependencies (from_id, to_id, dep_type, created_at) VALUES (?, ?, 'related', ?)`,
			fmt.Sprintf("LIV-%d", i), fmt.Sprintf("LIV-%d", i-1), "2026-01-01T00:00:00Z")
		require.NoError(t, err)
	}
	_, err := s.writeDB.ExecContext(context.Background(),
		`INSERT INTO dependencies (from_id, to_id, dep_type, created_at) VALUES ('LIV-10', 'LIV-9', 'discovered_from', ?)`,
		"2026-01-01T00:00:00Z")
	require.NoError(t, err)
}

// The checksum read from the live store is the checksum Export writes, for a
// store of no nodes, of a few, and of more than one page of each kind of row,
// with history off and on, and for the stores whose history Export attaches to
// one node only: duplicate uids (a supported, degraded state), a uid that is
// another node's id, and dependencies of one pair that differ only in type.
func TestStoreChecksum_MatchesExportChecksum(t *testing.T) {
	type setup func(t *testing.T, s *Store)
	for _, tc := range []struct {
		name    string
		nodes   int
		history bool
		setup   setup
	}{
		{"empty", 0, false, nil}, {"empty with history on", 0, true, nil}, {"one node", 1, false, nil},
		{"three nodes history on", 3, true, nil}, {"history off", 7, false, nil},
		{"several pages", 3*livePageRows + 5, true, nil}, {"several pages history off", 2*livePageRows + 1, false, nil},
		{"duplicate uids on neighbours", 6, true, func(t *testing.T, s *Store) {
			allowDuplicateUIDs(t, s)
			setUID(t, s, "LIV-3", "uid-3")
			setUID(t, s, "LIV-4", "uid-3") // key uid-3: Export attaches uid-3's history to LIV-4 only
		}},
		{"duplicate uids across pages", 3*livePageRows + 5, true, func(t *testing.T, s *Store) {
			allowDuplicateUIDs(t, s)
			setUID(t, s, "LIV-1", "dup-key")
			setUID(t, s, "LIV-99", "dup-key") // far apart in id order: the last owner is on a later page
			addHistoryRow(t, s, "d-1", "dup-key", "2026-01-04T00:00:00Z")
			addHistoryRow(t, s, "d-2", "dup-key", "2026-01-05T00:00:00Z")
		}},
		{"duplicate uids three times", 8, true, func(t *testing.T, s *Store) {
			allowDuplicateUIDs(t, s)
			for _, id := range []string{"LIV-2", "LIV-5", "LIV-7"} {
				setUID(t, s, id, "uid-3") // LIV-3 holds uid-3 too: four holders, the last is LIV-7
			}
		}},
		{"uid equal to another node's id", 7, true, func(t *testing.T, s *Store) {
			clearUID(t, s, "LIV-5")
			setUID(t, s, "LIV-2", "LIV-5") // LIV-5 has no uid, so its key is its id: both have key LIV-5
		}},
		{"uid equal to a later node's id across pages", 3*livePageRows + 5, true, func(t *testing.T, s *Store) {
			setUID(t, s, "LIV-99", "") // an empty uid, as a node of an old store has
			setUID(t, s, "LIV-1", "LIV-99")
		}},
		{"dependency ties", 70, true, func(t *testing.T, s *Store) { addDepTies(t, s, 70) }},
		{"dependency ties history off", 70, false, func(t *testing.T, s *Store) { addDepTies(t, s, 70) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := liveStore(t, tc.nodes, tc.history)
			if tc.setup != nil {
				tc.setup(t, s)
			}
			exp, err := s.Export(context.Background(), "", "")
			require.NoError(t, err)
			assert.Equal(t, exp.Checksum, liveChecksum(t, s))
			if tc.history && tc.nodes > 0 {
				assert.NotEmpty(t, exp.History, "the fixture must carry orphan history")
				withHistory := 0
				for i := range exp.Nodes {
					if len(exp.Nodes[i].History) > 0 {
						withHistory++
					}
				}
				assert.NotZero(t, withHistory, "the fixture must carry node history")
			}
		})
	}
}

// Export puts the history of a key held by several nodes on the last of them
// only, so the fixtures above would be vacuous if no node lost its history.
func TestStoreChecksum_DuplicateUIDFixtureAttachesHistoryToOneNode(t *testing.T) {
	s := liveStore(t, 6, true)
	allowDuplicateUIDs(t, s)
	setUID(t, s, "LIV-3", "uid-3")
	setUID(t, s, "LIV-4", "uid-3")
	exp, err := s.Export(context.Background(), "", "")
	require.NoError(t, err)
	holders := 0
	for _, n := range exp.Nodes {
		if n.UID == "uid-3" && len(n.History) > 0 {
			holders++
			assert.Equal(t, "LIV-4", n.ID)
		}
	}
	assert.Equal(t, 1, holders)
}

// The checksum of a store whose text is not valid UTF-8 or holds U+FFFD is still
// Export's (MTIX-107.39), also when a node's own history key is not valid UTF-8.
func TestStoreChecksum_InvalidUTF8TextMatchesExport(t *testing.T) {
	ctx := context.Background()
	s := liveStore(t, 2, true)
	_, err := s.writeDB.ExecContext(ctx, `UPDATE nodes SET title = CAST(x'61ff62' AS TEXT), description = 'a�b' WHERE id = 'LIV-1'`)
	require.NoError(t, err)
	addHistoryRow(t, s, "bad-1", string([]byte{'u', 0xfe}), "2026-01-03T00:00:00Z")
	badKey := string([]byte{'k', 0xff, 'b'})
	setUID(t, s, "LIV-2", badKey)
	addHistoryRow(t, s, "bad-2", badKey, "2026-01-03T00:00:00Z")
	exp, err := s.Export(ctx, "", "")
	require.NoError(t, err)
	assert.Equal(t, exp.Checksum, liveChecksum(t, s))
}

// A cursor that fails to close is reported, wrapped, and never hides the error
// that ended the read before it.
func TestAfterClose_ReportsTheCloseFailureWithoutHidingAnEarlierError(t *testing.T) {
	gone := errors.New("disk gone")
	err := afterClose(gone, "node", nil)
	require.ErrorIs(t, err, gone)
	assert.Contains(t, err.Error(), "close the node cursor")

	earlier := errors.New("scan failed")
	assert.Same(t, earlier, afterClose(gone, "node", earlier))
	assert.Same(t, earlier, afterClose(nil, "node", earlier))
	assert.NoError(t, afterClose(nil, "node", nil))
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
		{name: "liveNodeHashSQL", sql: liveNodeHashSQL, args: []any{"LIV-1"}, uses: "sqlite_autoindex_nodes_1", store: true},
		{name: "liveDepPageSQL", sql: liveDepPageSQL, args: []any{"", "", "", 8}, uses: "sqlite_autoindex_dependencies", store: true},
		{name: "liveDepSQL", sql: liveDepSQL, args: []any{"a", "b", "blocks"}, uses: "sqlite_autoindex_dependencies", store: true},
		{name: "liveHistoryPageSQL", sql: liveHistoryPageSQL, args: keyArgs([]string{"uid"}), uses: "idx_task_history_uid_ts", store: true},
		{name: "liveUIDHeldAfterSQL", sql: liveUIDHeldAfterSQL, args: keyArgs([]string{"uid"}, "LIV-1"), uses: "idx_nodes_uid", store: true},
		{name: "liveIDHeldAfterSQL", sql: liveIDHeldAfterSQL, args: keyArgs([]string{"LIV-2"}, "LIV-1"), uses: "sqlite_autoindex_nodes_1", store: true},
		{name: "liveOrphanPageSQL", sql: liveOrphanPageSQL, args: []any{"", "", "", 8}, store: true},
		{name: "liveHistoryEntrySQL", sql: liveHistoryEntrySQL, args: []any{"entry"}, uses: "sqlite_autoindex_task_history", store: true},
		{name: "liveInboxEventSQL", sql: liveInboxEventSQL, args: []any{"ev"}, uses: "sqlite_autoindex_sync_events", store: true},
		{name: "liveInboxAckSQL", sql: liveInboxAckSQL, args: []any{"agent", "ev"}, uses: "sqlite_autoindex_agent_inbox_ack", store: true},
		{name: "liveHistoryEventSQL", sql: liveHistoryEventSQL, args: []any{"u", "e", "f"}, uses: "idx_task_history_event", store: true},
		{name: "liveHistoryCutoffSQL", sql: liveHistoryCutoffSQL, args: []any{"u"}, uses: "sqlite_autoindex_history_retention_cutoff", store: true},
		{name: "liveNodeHasSQL", sql: liveNodeHasSQL, args: []any{"LIV-1"}, uses: "sqlite_autoindex_nodes_1", store: true},
		{name: "liveAgentSQL", sql: liveAgentSQL, args: []any{"a"}, uses: "sqlite_autoindex_agents_1", store: true},
		{name: "liveSessionSQL", sql: liveSessionSQL, args: []any{"s"}, uses: "sqlite_autoindex_sessions_1", store: true},
		{name: "stagedHistClearSQL", sql: stagedHistClearSQL, scans: 1},
		{name: "stagedHistAddSQL", sql: stagedHistAddSQL, args: []any{"i", "e", []byte("b")}},
		{name: "stagedHistFirstSQL", sql: stagedHistFirstSQL, args: []any{"i"}, uses: "sqlite_autoindex_stage_hist_1"},
		{name: "stagedHistBadSQL", sql: stagedHistBadSQL, args: []any{"i"}, uses: "sqlite_autoindex_stage_hist_1"},
		{name: "stagedHistPageSQL", sql: stagedHistPageSQL, args: []any{0, 8}, uses: "PRIMARY KEY"},
		{name: "stagedHistGroupSQL", sql: stagedHistGroupSQL, args: []any{"e"}, uses: "stage_hist_evk"},
		{name: "stagedHistGroupRestSQL", sql: stagedHistGroupRestSQL, args: []any{"e", "i"}, uses: "stage_hist_evk"},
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

// The statements that take a page of history keys have one placeholder per row
// of a page, so a full page binds them all.
func TestStagedQueries_MarksMatchThePage(t *testing.T) {
	assert.Equal(t, livePageRows, strings.Count(liveKeyMarks, "?"))
	assert.Equal(t, livePageRows, strings.Count(liveHistoryPageSQL, "?"))
	assert.Equal(t, livePageRows+1, strings.Count(liveUIDHeldAfterSQL, "?"))
	assert.Equal(t, livePageRows+1, strings.Count(liveIDHeldAfterSQL, "?"))
	assert.Len(t, keyArgs(nil, "x"), livePageRows+1)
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
	for _, name := range []string{"import_staged_validate.go", "import_staged_live.go", "import_staged_count.go", "import_staged_history.go"} {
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
