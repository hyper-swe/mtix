// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// The relay publisher frames the creation of a task that is on the board, live
// and under no parent without reading the lines of the event: its only line is
// the task itself and its own creation is the event (FR-21 §6.2,
// MTIX-112.17.16.37.2). RelayRootTasks names those tasks for a journal range;
// these tests pin it to what RelayOrderSubjects, the full read, says of the
// same events.

// rootFixture is a store with a live root, a child, a deleted root and a task
// that is no longer on the board.
type rootFixture struct {
	s                                  *sqlite.Store
	root, child, deleted, gone         string // uids
	rootCreate, childCreate, delCreate string // event ids of the creations
	goneCreate                         string
	last                               int64 // the newest journal rowid
}

func addRelayTask(t *testing.T, s *sqlite.Store, id, parent string, seq int) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	depth := 0
	if parent != "" {
		depth = 1
	}
	require.NoError(t, s.CreateNode(context.Background(), &model.Node{
		ID: id, ParentID: parent, Project: "PROJ", Depth: depth, Seq: seq,
		Title: "n" + id, Status: model.StatusOpen, Priority: model.PriorityMedium,
		Weight: 1.0, NodeType: model.NodeTypeStory, Creator: "test-agent",
		ContentHash: model.ComputeContentHash("n"+id, "", "", "", nil),
		CreatedAt:   now, UpdatedAt: now,
	}))
}

func uidAndCreation(t *testing.T, s *sqlite.Store, id string) (uid, creation string) {
	t.Helper()
	require.NoError(t, s.QueryRow(context.Background(), `SELECT uid FROM nodes WHERE id = ?`, id).Scan(&uid))
	require.NoError(t, s.QueryRow(context.Background(),
		`SELECT event_id FROM sync_events WHERE node_id = ? AND op_type = 'create_node'`, id).Scan(&creation))
	return uid, creation
}

func newRootFixture(t *testing.T) *rootFixture {
	t.Helper()
	ctx := context.Background()
	s := newTestStore(t)
	addRelayTask(t, s, "PROJ-1", "", 1)
	addRelayTask(t, s, "PROJ-1.1", "PROJ-1", 2)
	addRelayTask(t, s, "PROJ-2", "", 3)
	addRelayTask(t, s, "PROJ-3", "", 4)
	require.NoError(t, s.DeleteNode(ctx, "PROJ-2", false, "test-agent"))
	f := &rootFixture{s: s}
	f.root, f.rootCreate = uidAndCreation(t, s, "PROJ-1")
	f.child, f.childCreate = uidAndCreation(t, s, "PROJ-1.1")
	f.deleted, f.delCreate = uidAndCreation(t, s, "PROJ-2")
	f.gone, f.goneCreate = uidAndCreation(t, s, "PROJ-3")
	_, err := s.WriteDB().ExecContext(ctx, `DELETE FROM nodes WHERE id = 'PROJ-3'`)
	require.NoError(t, err)
	require.NoError(t, s.QueryRow(ctx, `SELECT MAX(rowid) FROM sync_events`).Scan(&f.last))
	return f
}

func (f *rootFixture) seqOf(t *testing.T, eventID string) int64 {
	t.Helper()
	var seq int64
	require.NoError(t, f.s.QueryRow(context.Background(),
		`SELECT rowid FROM sync_events WHERE event_id = ?`, eventID).Scan(&seq))
	return seq
}

// TestRelayRootTasks_LiveParentlessTaskOnly_IsTheOnlyOneReported: a task under
// a parent, a deleted task and a task gone from the board are not root tasks.
func TestRelayRootTasks_LiveParentlessTaskOnly_IsTheOnlyOneReported(t *testing.T) {
	f := newRootFixture(t)
	got, err := f.s.RelayRootTasks(context.Background(), 0, f.last)
	require.NoError(t, err)
	require.Equal(t, map[string]bool{f.root: true}, got)
}

// TestRelayRootTasks_RangeIsAfterExclusiveUpToInclusive: only the creations in
// (after, upTo] are read, and an empty or reversed range asks nothing.
func TestRelayRootTasks_RangeIsAfterExclusiveUpToInclusive(t *testing.T) {
	f := newRootFixture(t)
	ctx := context.Background()
	at := f.seqOf(t, f.rootCreate)

	got, err := f.s.RelayRootTasks(ctx, at-1, at)
	require.NoError(t, err)
	require.Equal(t, map[string]bool{f.root: true}, got, "upTo is inclusive and after is exclusive")

	got, err = f.s.RelayRootTasks(ctx, at, f.last)
	require.NoError(t, err)
	require.Empty(t, got, "the creation at after is not in the range")

	got, err = f.s.RelayRootTasks(ctx, at-1, at-1)
	require.NoError(t, err)
	require.Empty(t, got)
	got, err = f.s.RelayRootTasks(ctx, f.last, 0)
	require.NoError(t, err)
	require.Empty(t, got)
}

// TestRelayRootTasks_UidSharedWithATaskUnderAParent_IsNotReported: a store
// written before the unique uid index can hold one uid on two tasks; the full
// read walks the lines of both, so the root is not reported while any task
// with its uid is placed or deleted.
func TestRelayRootTasks_UidSharedWithATaskUnderAParent_IsNotReported(t *testing.T) {
	f := newRootFixture(t)
	ctx := context.Background()
	w := f.s.WriteDB()
	_, err := w.ExecContext(ctx, `DROP INDEX idx_nodes_uid`)
	require.NoError(t, err)
	_, err = w.ExecContext(ctx, `UPDATE nodes SET uid = ? WHERE id = 'PROJ-1.1'`, f.root)
	require.NoError(t, err)

	got, err := f.s.RelayRootTasks(ctx, 0, f.last)
	require.NoError(t, err)
	require.Empty(t, got)
}

// TestRelayRootTasks_AgreesWithRelayOrderSubjects pins the shortcut to the full
// read: for every creation event of the fixture, the uid is reported exactly
// when the full read shows one line, the task itself, live, whose creations
// include the event.
func TestRelayRootTasks_AgreesWithRelayOrderSubjects(t *testing.T) {
	f := newRootFixture(t)
	ctx := context.Background()
	creations := []string{f.rootCreate, f.childCreate, f.delCreate, f.goneCreate}
	uids := []string{f.root, f.child, f.deleted, f.gone}
	roots, err := f.s.RelayRootTasks(ctx, 0, f.last)
	require.NoError(t, err)
	subjects, err := f.s.RelayOrderSubjects(ctx, creations)
	require.NoError(t, err)
	for i, creation := range creations {
		ev, ok := subjects[creation]
		require.True(t, ok, "the full read answers for %s", creation)
		simple := !ev.Gone && len(ev.Lines) == 1 && ev.Lines[0].Own && ev.Lines[0].Depth == 0 &&
			!ev.Lines[0].Deleted && includesCreation(ev.Lines[0].Creations, creation)
		require.Equal(t, simple, roots[uids[i]],
			"creation %d: the shortcut and the full read agree (lines %+v)", i, ev.Lines)
	}
	require.True(t, roots[f.root], "premise: the fixture has a root task")
	require.True(t, subjects[f.goneCreate].Gone, "premise: the fixture has a task gone from the board")
}

func includesCreation(cs []sqlite.RelayOrderCreation, id string) bool {
	for _, c := range cs {
		if c.EventID == id {
			return true
		}
	}
	return false
}

// TestHasRelayOwed_FollowsTheTable: false on an empty table, true while a row
// is owed, false again once it leaves.
func TestHasRelayOwed_FollowsTheTable(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	require.NoError(t, s.AdvanceRelayPushCursor(ctx, 5, 6))
	has, err := s.HasRelayOwed(ctx)
	require.NoError(t, err)
	require.False(t, has)

	require.NoError(t, s.MarkRelayFramingHeld(ctx, 7, []sqlite.RelayOwedRow{owedRow("ev-1")}))
	has, err = s.HasRelayOwed(ctx)
	require.NoError(t, err)
	require.True(t, has)

	pos, err := s.RelayPushCursor(ctx)
	require.NoError(t, err)
	require.NoError(t, s.MarkRelayReleasing(ctx, []string{"ev-1"}))
	require.NoError(t, s.CommitRelayRelease(ctx, []string{"ev-1"}, pos.PubEpoch, 2))
	has, err = s.HasRelayOwed(ctx)
	require.NoError(t, err)
	require.False(t, has, "a released row leaves the table")
}
