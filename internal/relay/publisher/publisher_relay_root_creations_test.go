// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher_test

import (
	"context"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/publisher"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// The publish pass reads the lines of an event only for the events that can
// be held (MTIX-112.17.16.37.2): the creation of a task on the board under no
// parent is never owed, and a pass over an empty relay_owed has nothing to
// record or clear. These tests count what a pass asks of the store, and keep
// the cases that must still be asked.

// askedJournal counts the reads and writes of the owed machinery a pass makes.
type askedJournal struct {
	publisher.Journal
	subjectIDs  []string // every event id RelayOrderSubjects was asked about
	markHeld    int      // MarkRelayFramingHeld calls
	readOwed    int      // ReadRelayOwed calls
	hasOwedCall int      // HasRelayOwed calls
}

func (a *askedJournal) RelayOrderSubjects(ctx context.Context, ids []string) (map[string]sqlite.RelayOrderEvent, error) {
	a.subjectIDs = append(a.subjectIDs, ids...)
	return a.Journal.RelayOrderSubjects(ctx, ids)
}

func (a *askedJournal) MarkRelayFramingHeld(ctx context.Context, upTo int64, held []sqlite.RelayOwedRow) error {
	a.markHeld++
	return a.Journal.MarkRelayFramingHeld(ctx, upTo, held)
}

func (a *askedJournal) ReadRelayOwed(ctx context.Context) ([]sqlite.RelayOwedRow, error) {
	a.readOwed++
	return a.Journal.ReadRelayOwed(ctx)
}

func (a *askedJournal) HasRelayOwed(ctx context.Context) (bool, error) {
	a.hasOwedCall++
	return a.Journal.HasRelayOwed(ctx)
}

func (r *rig) askedPublisher(t *testing.T) (*publisher.Publisher, *askedJournal) {
	t.Helper()
	a := &askedJournal{Journal: r.store}
	cfg := r.config()
	cfg.Journal = a
	p, err := publisher.New(cfg)
	require.NoError(t, err)
	return p, a
}

// TestPublisher_RootCreationsOverEmptyOwedTable_AsksForNoLinesAndRecordsNothing:
// a batch of creations of tasks under no parent is framed in journal order; the
// pass reads no lines for them, opens no transaction to record held rows and
// reads no owed rows.
func TestPublisher_RootCreationsOverEmptyOwedTable_AsksForNoLinesAndRecordsNothing(t *testing.T) {
	r := newRig(t)
	var want []string
	for _, id := range []string{"PROJ-1", "PROJ-2", "PROJ-3"} {
		want = append(want, r.task(t, id, ""))
	}
	p, asked := r.askedPublisher(t)

	n, err := p.PublishPending(context.Background())
	require.NoError(t, err)
	require.Equal(t, 3, n)
	require.Equal(t, want, r.publishedEvents(t), "the creations are framed in journal order")
	require.Empty(t, asked.subjectIDs, "no lines are read for a creation of a task under no parent")
	require.Zero(t, asked.markHeld, "nothing is held and nothing is owed: no decision to record")
	require.Zero(t, asked.readOwed, "the pass saw relay_owed empty")
	require.Equal(t, 1, asked.hasOwedCall)
}

// TestPublisher_CreationUnderUnframedParent_StillAsksForItsLinesAndIsHeld: the
// child of a task whose creation is not in the journal is not a root task; its
// lines are read, it is held, and it goes out after the parent's creation does.
// The root creation beside it is framed without a read.
func TestPublisher_CreationUnderUnframedParent_StillAsksForItsLinesAndIsHeld(t *testing.T) {
	r := newRig(t)
	root := r.task(t, "PROJ-3", "")
	r.task(t, "PROJ-1", "")
	child := r.task(t, "PROJ-1.1", "PROJ-1")
	relog := r.unlog(t, "PROJ-1")
	p, asked := r.askedPublisher(t)

	_, err := p.PublishPending(context.Background())
	require.NoError(t, err)
	require.Equal(t, []string{root}, r.publishedEvents(t), "the child waits for its parent's creation")
	require.Equal(t, []string{child}, asked.subjectIDs, "only the child's lines are read")
	require.Equal(t, 1, asked.markHeld, "the held child is recorded before the append")

	relog()
	r.converge(t, p)
	m := r.medium(t)
	require.Len(t, m.find(child), 1, "the child is released once")
	parent := r.eventsOf(t, "PROJ-1", "create_node")[0]
	require.Len(t, m.find(parent), 1, "the parent's creation arrived and is framed")
	require.Greater(t, m.find(child)[0].flat, m.find(parent)[0].flat, "the child follows its parent")
}

// TestPublisher_RootCreationOverOwedTable_RecordsTheDecisionAndReadsTheOwedRows:
// with a row owed, a batch that holds nothing still runs the decision (it
// clears the owed rows it no longer holds) and the release plan reads the owed
// rows.
func TestPublisher_RootCreationOverOwedTable_RecordsTheDecisionAndReadsTheOwedRows(t *testing.T) {
	r := newRig(t)
	h := r.newHeldEdit(t, 1)
	p, asked := r.askedPublisher(t)
	_, err := p.PublishPending(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, asked.subjectIDs, "premise: the first pass held the edit")
	require.Equal(t, []string{h.x}, r.publishedEvents(t))

	r.task(t, "PROJ-9", "")
	asked.markHeld, asked.readOwed = 0, 0
	_, err = p.PublishPending(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, asked.markHeld, "an owed table is not skipped")
	require.GreaterOrEqual(t, asked.readOwed, 1)
}
