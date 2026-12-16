// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// MTIX-112.17.16.45: backfill emits a live child of a soft-deleted parent
// without a parent. The peer that applies it must keep the child ID, and the
// child number must not raise the ROOT id counter of the project: a child
// numbered near the limit would otherwise exhaust the root numbers. The
// number belongs to the counter of the namespace its ID names.
func TestBackfill_LiveChildOfDeletedParent_DoesNotAdvanceRootCounter(t *testing.T) {
	source, peer := backfillBehaviorStore(t), backfillBehaviorStore(t)
	ctx := t.Context()
	require.NoError(t, source.CreateNode(ctx, backfillBehaviorNode(1)))
	require.NoError(t, source.CreateNode(ctx, backfillBehaviorNode(4)))
	seedBackfillNode(t, source, "TEST-4.50", "TEST-4", 1, 50, backfillCreated)
	require.NoError(t, source.DeleteNode(ctx, "TEST-4", false, "legacy-owner"))
	clearBackfillJournal(t, source)

	_, err := source.Backfill(ctx, false)
	require.NoError(t, err)
	replayBackfill(t, peer, backfillEvents(t, source))

	require.Equal(t, [][]any{{"TEST-1"}, {"TEST-4.50"}},
		backfillRawRows(t, peer.WriteDB(), "SELECT id FROM nodes ORDER BY id"))
	require.Equal(t, [][]any{{"TEST:", int64(4)}, {"TEST:TEST-4", int64(50)}},
		backfillRawRows(t, peer.WriteDB(), "SELECT key, value FROM sequences ORDER BY key"),
		"root counter holds the deleted parent's root number 4, never the child number 50; the child number lands in its own namespace")
}

// MTIX-112.17.16.45: a peer that applied a parentless live child TEST-4.50 of
// a soft-deleted root TEST-4 must never issue the root number 4 again, or the
// new TEST-4 would own TEST-4.50 by id prefix.
func TestSequenceAdvance_ParentlessChild_RaisesAncestorCounters(t *testing.T) {
	source, peer := backfillBehaviorStore(t), backfillBehaviorStore(t)
	ctx := t.Context()
	require.NoError(t, source.CreateNode(ctx, backfillBehaviorNode(1)))
	require.NoError(t, source.CreateNode(ctx, backfillBehaviorNode(4)))
	seedBackfillNode(t, source, "TEST-4.50", "TEST-4", 1, 50, backfillCreated)
	require.NoError(t, source.DeleteNode(ctx, "TEST-4", false, "legacy-owner"))
	clearBackfillJournal(t, source)
	_, err := source.Backfill(ctx, false)
	require.NoError(t, err)
	replayBackfill(t, peer, backfillEvents(t, source))

	got := []int{}
	for range 3 {
		n, err := peer.NextSequence(ctx, "TEST:")
		require.NoError(t, err)
		got = append(got, n)
	}
	require.Equal(t, []int{5, 6, 7}, got,
		"root number 4 is named by live TEST-4.50 and must not be reissued")
}

// MTIX-112.17.16.45: every ancestor namespace of a parentless child id rises
// to that ancestor's own number, never to the child's: TEST-4.5.7 whose
// parent TEST-4.5 is soft-deleted raises TEST-4.5 to 7, TEST-4 to 5 and the
// root to 4.
func TestSequenceAdvance_ParentlessDeepChild_RaisesEveryAncestorToItsOwnNumber(t *testing.T) {
	source, peer := backfillBehaviorStore(t), backfillBehaviorStore(t)
	ctx := t.Context()
	require.NoError(t, source.CreateNode(ctx, backfillBehaviorNode(4)))
	seedBackfillNode(t, source, "TEST-4.5", "TEST-4", 1, 5, backfillCreated)
	seedBackfillNode(t, source, "TEST-4.5.7", "TEST-4.5", 2, 7, backfillCreated)
	require.NoError(t, source.DeleteNode(ctx, "TEST-4.5", false, "legacy-owner"))
	clearBackfillJournal(t, source)
	_, err := source.Backfill(ctx, false)
	require.NoError(t, err)
	replayBackfill(t, peer, backfillEvents(t, source))

	require.Equal(t, [][]any{{"TEST:", int64(4)}, {"TEST:TEST-4", int64(5)}, {"TEST:TEST-4.5", int64(7)}},
		backfillRawRows(t, peer.WriteDB(), "SELECT key, value FROM sequences ORDER BY key"))
}
