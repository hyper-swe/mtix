// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-2.3.2.3.1: the live-store checksum and the staged dry run stay within a
// fixed heap ceiling whatever the size of the store, measured on two stores
// (1000 and 8000 nodes of 2 KiB each, with history and dependencies). Written
// red-first.
package sqlite

import (
	"context"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The two store sizes: the larger is eight times the smaller. A store of 8000
// nodes of 2 KiB with history is about 24 MiB of rows, three times the ceiling,
// so a read that keeps every row cannot stay under it.
const (
	memSmallStore = 1000
	memLargeStore = 8000
)

// The statements that grow a store of n nodes (BIG-000000 ...) in a few
// statements, each with a bound parameter for what varies; they are test
// fixtures, not production SQL.
const (
	memSeedNodesSQL = `WITH RECURSIVE seq(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM seq WHERE i < ?)
		INSERT INTO nodes (id, depth, seq, project, title, description, node_type, status, weight, content_hash, created_at, updated_at)
		SELECT printf('BIG-%06d', i), 0, i, 'STG', printf('node %d', i), ?, 'epic', 'open', 1, 'h',
			'2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z' FROM seq`
	memSeedDepsSQL = `WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM seq WHERE i < ?)
		INSERT INTO dependencies (from_id, to_id, dep_type, created_at)
		SELECT printf('BIG-%06d', i), printf('BIG-%06d', i - 1), 'blocks', '2026-01-01T00:00:00Z' FROM seq`
	memSeedHistorySQL = `WITH RECURSIVE seq(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM seq WHERE i < ?)
		INSERT INTO task_history (entry_id, task_uid, ts, actor, origin, kind, field, old_value, new_value, event_id)
		SELECT printf('e-%06d-' || ?, i), printf('BIG-%06d', i), '2026-01-01T00:00:0' || ? || 'Z', 'a', 'local', 'change', 'title',
			NULL, '"x"', printf('ev-%06d-' || ?, i) FROM seq`
	memSeedOrphansSQL = `WITH RECURSIVE seq(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM seq WHERE i < ?)
		INSERT INTO task_history (entry_id, task_uid, ts, actor, origin, kind, field, old_value, new_value, event_id)
		SELECT printf('o-%06d', i), printf('gone-%06d', i), '2026-01-03T00:00:00Z', 'a', 'local', 'change', 'title',
			NULL, '"x"', printf('ev-o-%06d', i) FROM seq WHERE i % 4 = 0`
)

// bigLiveStore returns a store of nodes nodes of stageNodeBody bytes of
// description, each with two history entries and a dependency on the one before,
// and an orphan history entry for every fourth node. History export is on.
func bigLiveStore(t *testing.T, nodes int) *Store {
	t.Helper()
	ctx := context.Background()
	s := newInternalTestStore(t)
	s.historyExport = func() bool { return true }
	filler := strings.Repeat("lorem ipsum dolor sit amet ", stageNodeBody/27+1)[:stageNodeBody]
	for _, seed := range []struct {
		sql  string
		args []any
	}{
		{memSeedNodesSQL, []any{nodes - 1, filler}},
		{memSeedDepsSQL, []any{nodes - 1}},
		{memSeedHistorySQL, []any{nodes - 1, "a", "1", "a"}},
		{memSeedHistorySQL, []any{nodes - 1, "b", "2", "b"}},
		{memSeedOrphansSQL, []any{nodes - 1}},
	} {
		_, err := s.writeDB.ExecContext(ctx, seed.sql, seed.args...)
		require.NoError(t, err)
	}
	return s
}

// stageFile stages the export file at path, and removes the staging database
// when the test ends.
func stageFile(t *testing.T, path string) *StagedExport {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer func() { require.NoError(t, f.Close()) }()
	st, err := StageExport(context.Background(), f, t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	return st
}

// assertBoundedPeaks checks the peaks of the small and the large store against
// the ceiling of slice 1, and that the larger store (eight times the rows) does
// not peak by more than stagePeakGrowthLimit over the smaller: a heap that holds
// the rows of a page grows by nothing between the two, one that collects every
// page grows by tens of MiB (the mutation that keeps every page).
func assertBoundedPeaks(t *testing.T, what string, small, large uint64) {
	t.Helper()
	t.Logf("%s: peak heap over start %d KiB at %d nodes, %d KiB at %d (ceiling %d MiB, growth limit %d MiB)",
		what, small>>10, memSmallStore, large>>10, memLargeStore, stageHeapCeiling>>20, stagePeakGrowthLimit>>20)
	assert.LessOrEqual(t, small, uint64(stageHeapCeiling), "%s at %d nodes", what, memSmallStore)
	assert.LessOrEqual(t, large, uint64(stageHeapCeiling), "%s at %d nodes", what, memLargeStore)
	if large > small {
		assert.LessOrEqual(t, large-small, uint64(stagePeakGrowthLimit), "%s grows with the store", what)
	}
}

// The checksum of the live store is read page by page: its peak heap over the
// start stays under the ceiling and does not grow between a store of 1000 nodes
// and one of 8000 (each node, with 2 KiB of text and two history entries, would
// add about 3 KiB a node if the pages were collected, 24 MiB over the whole
// store). The Go heap is measured, as in slice 1: SQLite's page cache lives
// outside it. The checksum of the small store is Export's.
func TestStoreChecksum_PeakHeapDoesNotScaleWithStore(t *testing.T) {
	if testing.Short() {
		t.Skip("generates a large store")
	}
	defer debug.SetGCPercent(debug.SetGCPercent(20))
	peak := func(nodes int) uint64 {
		s := bigLiveStore(t, nodes)
		var sum string
		p := peakHeapOver(func() { sum = liveChecksum(t, s) })
		require.NotEmpty(t, sum)
		if nodes == memSmallStore {
			exp, err := s.Export(context.Background(), "", "")
			require.NoError(t, err)
			assert.Equal(t, exp.Checksum, sum)
		}
		return p
	}
	assertBoundedPeaks(t, "storeChecksumTx", peak(memSmallStore), peak(memLargeStore))
}

// The dry run of a staged board against the live store of the same size, merge
// and replace, reads one node at a time on both sides: its peak heap over the
// start stays under the ceiling and does not grow between 1000 and 8000 nodes.
func TestDryRunStaged_PeakHeapDoesNotScaleWithBoard(t *testing.T) {
	if testing.Short() {
		t.Skip("generates a large store and board")
	}
	defer debug.SetGCPercent(debug.SetGCPercent(20))
	peak := func(nodes int) uint64 {
		s := bigLiveStore(t, nodes)
		path := filepath.Join(t.TempDir(), "board.json")
		writeLargeBoard(t, path, nodes)
		st := stageFile(t, path)
		var worst uint64
		for _, mode := range []ImportMode{ImportModeMerge, ImportModeReplace} {
			var got StagedDryRun
			var err error
			p := peakHeapOver(func() { got, err = s.DryRunStaged(context.Background(), st, mode, 0) })
			require.NoError(t, err)
			assert.NotZero(t, got.Changes, "mode %s", mode)
			assert.NotEmpty(t, got.StoreChecksum)
			worst = max(worst, p)
		}
		return worst
	}
	assertBoundedPeaks(t, "DryRunStaged", peak(memSmallStore), peak(memLargeStore))
}
