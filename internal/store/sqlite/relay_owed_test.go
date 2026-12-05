// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// DOCUMENTED ABSENCE (compile-red on main; build tag redfirst_37_2 keeps the
// rest of the package compiling, and the loop drops the tag once the store
// operations exist): main has no relay_owed table and none of the operations
// below. The names and shapes follow design r3 sections 2 and 5; the row type
// sqlite.RelayOwedRow and its fields are this file's proposal.

// owedRow is one held event of a task with no in-order logged creation.
func owedRow(id string) sqlite.RelayOwedRow {
	return sqlite.RelayOwedRow{EventID: id, SubjectUID: "uid-of-" + id, SubjectNode: "PROJ-2"}
}

// TestCommitRelayRelease_AdvancesNextRSWithoutMovingCursor is design r3 T4
// (store side): the commit of a release run stores next_rs (never lower, for
// the current epoch) and deletes the released rows, and the journal cursor
// does not move.
func TestCommitRelayRelease_AdvancesNextRSWithoutMovingCursor(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	require.NoError(t, s.AdvanceRelayPushCursor(ctx, 5, 6))
	require.NoError(t, s.MarkRelayFramingHeld(ctx, 7, []sqlite.RelayOwedRow{owedRow("ev-1"), owedRow("ev-2")}))
	require.NoError(t, s.MarkRelayReleasing(ctx, []string{"ev-1", "ev-2"}))
	pos, err := s.RelayPushCursor(ctx)
	require.NoError(t, err)

	require.NoError(t, s.CommitRelayRelease(ctx, []string{"ev-1", "ev-2"}, pos.PubEpoch, 9))
	after, err := s.RelayPushCursor(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(5), after.Seq, "the journal cursor does not move")
	require.Equal(t, uint64(9), after.NextRS, "next_rs covers the released run")
	owed, err := s.ReadRelayOwed(ctx)
	require.NoError(t, err)
	require.Empty(t, owed, "the released rows are gone in the same transaction")

	require.NoError(t, s.MarkRelayFramingHeld(ctx, 8, []sqlite.RelayOwedRow{owedRow("ev-3")}))
	require.NoError(t, s.MarkRelayReleasing(ctx, []string{"ev-3"}))
	require.NoError(t, s.CommitRelayRelease(ctx, []string{"ev-3"}, pos.PubEpoch, 7))
	low, err := s.RelayPushCursor(ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(9), low.NextRS, "next_rs never moves backwards")
}

// TestCommitRelayRelease_EpochChanged_ChangesNothingAndErrors is audit r3 N4/C4:
// ResetPeer bumped the epoch between the append and the commit. The commit
// changes nothing (the owed rows, held since the epoch change, and next_rs
// stay) and returns an error wrapping model.ErrConflict, so the next pass
// releases the rows again under the new epoch.
func TestCommitRelayRelease_EpochChanged_ChangesNothingAndErrors(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	require.NoError(t, s.AdvanceRelayPushCursor(ctx, 5, 6))
	require.NoError(t, s.MarkRelayFramingHeld(ctx, 7, []sqlite.RelayOwedRow{owedRow("ev-1")}))
	require.NoError(t, s.MarkRelayReleasing(ctx, []string{"ev-1"}))
	old, err := s.RelayPushCursor(ctx)
	require.NoError(t, err)
	require.NoError(t, s.ResetRelayPublisher(ctx, 0, 1))
	reset, err := s.RelayPushCursor(ctx)
	require.NoError(t, err)
	require.NotEqual(t, old.PubEpoch, reset.PubEpoch, "premise: the epoch moved")
	// The epoch change itself returns every releasing row to held (FR-21
	// §6.2a item 4); the stale commit must leave that state as it is.
	owedAtReset, err := s.ReadRelayOwed(ctx)
	require.NoError(t, err)
	require.Len(t, owedAtReset, 1)
	require.Equal(t, "held", owedAtReset[0].State, "the epoch change returned the releasing row to held")

	err = s.CommitRelayRelease(ctx, []string{"ev-1"}, old.PubEpoch, 9)
	require.ErrorIs(t, err, model.ErrConflict)
	after, err := s.RelayPushCursor(ctx)
	require.NoError(t, err)
	require.Equal(t, reset, after, "the commit under a stale epoch changes nothing")
	owed, err := s.ReadRelayOwed(ctx)
	require.NoError(t, err)
	require.Len(t, owed, 1)
	require.Equal(t, owedAtReset, owed, "the stale commit leaves the owed rows as they were")
}

// TestDiscardLocal_ClearsRelayOwedInGenerationTx is design r3 T7 (store half):
// DiscardLocal wipes the journal and bumps its generation, so the held rows
// that index into it go in the same transaction. A row left behind would name
// an event of the old journal.
func TestDiscardLocal_ClearsRelayOwedInGenerationTx(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	addressThree(t, s, "opus")
	require.NoError(t, s.MarkRelayFramingHeld(ctx, 1, []sqlite.RelayOwedRow{owedRow("ev-1")}))
	before, err := s.ReadRelayOwed(ctx)
	require.NoError(t, err)
	require.Len(t, before, 1)
	gen, err := s.JournalGeneration(ctx)
	require.NoError(t, err)

	require.NoError(t, sqlite.DiscardLocal(ctx, s, discardMtixDir(t)))
	after, err := s.ReadRelayOwed(ctx)
	require.NoError(t, err)
	require.Empty(t, after, "no held row outlives the journal it indexes into")
	next, err := s.JournalGeneration(ctx)
	require.NoError(t, err)
	require.Equal(t, gen+1, next, "cleared in the same transaction as the generation bump")
}
