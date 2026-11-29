// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-2.3.2.3.1: the live-store checksum reads the dependencies and the history
// that names no node one page at a time too: stores whose rows are mostly
// dependencies, or mostly such history, stay within the heap ceiling and do not
// peak higher as they grow tenfold. Written red-first.
package sqlite

import (
	"context"
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	memFanDepth  = 32    // each node depends on the 32 before it
	memDepSmall  = 200   // nodes: about 6 thousand dependencies
	memDepLarge  = 2000  // nodes: about 63 thousand dependencies
	memOrphSmall = 6400  // history entries that name no node
	memOrphLarge = 64000 // each entry is about 200 bytes in a slice: 12 MiB
)

// Seeds for the two shapes: dependencies from each node to the memFanDepth
// before it, and history entries of tasks that are no node. Test fixtures, with
// bound parameters, not production SQL.
const (
	memSeedFanDepsSQL = `WITH RECURSIVE seq(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM seq WHERE i < ?)
		INSERT INTO dependencies (from_id, to_id, dep_type, created_at)
		SELECT printf('BIG-%06d', a.i), printf('BIG-%06d', b.i), 'blocks', '2026-01-01T00:00:00Z'
		FROM seq a JOIN seq b ON b.i < a.i AND b.i >= a.i - ?`
	memSeedOrphanRowsSQL = `WITH RECURSIVE seq(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM seq WHERE i < ?)
		INSERT INTO task_history (entry_id, task_uid, ts, actor, origin, kind, field, old_value, new_value, event_id)
		SELECT printf('p-%06d', i), printf('gone-%06d', i), '2026-01-03T00:00:00Z', 'a', 'local', 'change', 'title',
			NULL, '"x"', printf('ev-p-%06d', i) FROM seq`
)

// peakOfChecksum builds a store with the seed, reads its checksum, and returns the
// peak heap the read reached over its start.
func peakOfChecksum(t *testing.T, seed func(t *testing.T, s *Store)) uint64 {
	t.Helper()
	s := newInternalTestStore(t)
	s.historyExport = func() bool { return true }
	seed(t, s)
	var sum string
	peak := peakHeapOver(func() { sum = liveChecksum(t, s) })
	require.NotEmpty(t, sum)
	return peak
}

func seedFanDeps(nodes int) func(t *testing.T, s *Store) {
	return func(t *testing.T, s *Store) {
		t.Helper()
		for _, seed := range []struct {
			sql  string
			args []any
		}{
			{memSeedNodesSQL, []any{nodes - 1, ""}},
			{memSeedFanDepsSQL, []any{nodes - 1, memFanDepth}},
		} {
			_, err := s.writeDB.ExecContext(context.Background(), seed.sql, seed.args...)
			require.NoError(t, err)
		}
	}
}

func seedOrphans(rows int) func(t *testing.T, s *Store) {
	return func(t *testing.T, s *Store) {
		t.Helper()
		_, err := s.writeDB.ExecContext(context.Background(), memSeedOrphanRowsSQL, rows-1)
		require.NoError(t, err)
	}
}

// assertBoundedAt checks a small and a large peak, ten times apart in rows, against
// the ceiling of slice 1 and its growth limit.
func assertBoundedAt(t *testing.T, what string, small, large uint64) {
	t.Helper()
	t.Logf("%s: peak heap over start %d KiB (small) and %d KiB (large, ten times the rows); ceiling %d MiB, growth limit %d MiB",
		what, small>>10, large>>10, stageHeapCeiling>>20, stagePeakGrowthLimit>>20)
	assert.LessOrEqual(t, small, uint64(stageHeapCeiling), "%s, small store", what)
	assert.LessOrEqual(t, large, uint64(stageHeapCeiling), "%s, large store", what)
	if large > small {
		assert.LessOrEqual(t, large-small, uint64(stagePeakGrowthLimit), "%s grows with the store", what)
	}
}

// The dependencies are read a page at a time: a store of 63 thousand of them (about
// 8 MiB as a slice) does not peak above one of 6 thousand, so collecting every
// dependency row into a slice fails.
func TestStoreChecksum_PeakHeapDoesNotScaleWithDependencies(t *testing.T) {
	if testing.Short() {
		t.Skip("generates a large store")
	}
	defer debug.SetGCPercent(debug.SetGCPercent(20))
	assertBoundedAt(t, "storeChecksumTx over dependencies",
		peakOfChecksum(t, seedFanDeps(memDepSmall)), peakOfChecksum(t, seedFanDeps(memDepLarge)))
}

// The history that names no node is read a page at a time: a store of 64 thousand
// such entries (about 12 MiB as a slice) does not peak above one of 6400, so
// collecting every orphan entry into a slice fails.
func TestStoreChecksum_PeakHeapDoesNotScaleWithOrphanHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("generates a large store")
	}
	defer debug.SetGCPercent(debug.SetGCPercent(20))
	assertBoundedAt(t, "storeChecksumTx over orphan history",
		peakOfChecksum(t, seedOrphans(memOrphSmall)), peakOfChecksum(t, seedOrphans(memOrphLarge)))
}
