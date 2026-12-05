// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher_test

import (
	"context"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/publisher"
	"github.com/stretchr/testify/require"
)

// Relay publishing holds the events of a task whose creation is not framed
// before them and releases them into a fresh segment once it is
// (MTIX-112.17.16.37.2; founder rulings DESK-1.375, DESK-1.513; design r3).
// A relay peer never receives such a task, so it would quarantine every one
// of its events.

// TestPublisher_CreationPulledAfterHeldEdit_ReleasesInFreshSegmentAfterCreation
// is design r3 T2: the edit is journaled while the task has no logged
// creation, and the creation arrives later as a higher journal row. The edit
// is not on the medium until the creation is framed, then goes out once, after
// it, alone in a fresh segment; a restart verifies the tail and does not
// diverge.
func TestPublisher_CreationPulledAfterHeldEdit_ReleasesInFreshSegmentAfterCreation(t *testing.T) {
	r := newRig(t)
	h := r.newHeldEdit(t, 1)
	ctx := context.Background()
	cfg := r.config()

	p, err := publisher.New(cfg)
	require.NoError(t, err)
	_, err = p.PublishPending(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{h.x}, r.publishedEvents(t),
		"only the logged task is framed; the edit of the task with no logged creation is held")

	h.relog()
	r.converge(t, p)
	r.requireReleasedOnceAfter(t, h.tc, h.e)

	restarted := r.restart(t, cfg)
	r.converge(t, restarted)
	require.False(t, restarted.Diverged(), "the next start finds the newest segment in journal order")
	r.requireReleasedOnceAfter(t, h.tc, h.e)
}

// TestPublisher_CreationAtHigherRowidThanEdit_HoldsThenReleases is design r3
// T3: the creation is pulled before the edit is first framed, so both are
// pending in one batch, the creation at the higher rowid. The batch frames the
// creation and holds the edit (in journal order the creation is not before
// it); a later pass releases the edit after the creation.
func TestPublisher_CreationAtHigherRowidThanEdit_HoldsThenReleases(t *testing.T) {
	r := newRig(t)
	h := r.newHeldEdit(t, 2)
	h.relog()
	ctx := context.Background()

	p, err := publisher.New(r.config())
	require.NoError(t, err)
	_, err = p.PublishPending(ctx)
	require.NoError(t, err)
	r.requireAbsent(t, h.e, "the creation is journaled after the edits")

	r.converge(t, p)
	r.requireReleasedOnceAfter(t, h.tc, h.e)
}

// TestPublisher_AllHeldBatch_CursorAdvancesPastHeldRows is audit r3 N3: a
// batch of BatchLimit held rows must advance the cursor over them, held rows
// included, or every later event is blocked behind them (the head-of-line
// blocking the founder rejected). One publishable row follows the batch.
func TestPublisher_AllHeldBatch_CursorAdvancesPastHeldRows(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	x := r.task(t, loggedTask, "")
	first, err := publisher.New(r.config())
	require.NoError(t, err)
	_, err = first.PublishPending(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{x}, r.publishedEvents(t))

	// Three edits of a task with no logged creation, then one publishable row.
	r.task(t, unloggedTask, "")
	var held []string
	for _, title := range []string{"edit a", "edit b", "edit c"} {
		held = append(held, r.edit(t, unloggedTask, title)...)
	}
	require.Len(t, held, 3)
	r.unlog(t, unloggedTask)
	y := r.task(t, "PROJ-3", "")

	cfg := r.config()
	cfg.BatchLimit = len(held) // the next batch is exactly the held edits
	p, err := publisher.New(cfg)
	require.NoError(t, err)
	n, err := p.PublishPending(ctx)
	require.NoError(t, err)
	require.Zero(t, n, "nothing in an all-held batch is appended")
	r.requireAbsent(t, held, "all three edits are held")
	lastHeld := r.journalSeqs(t, held)[held[len(held)-1]]
	pos, err := r.store.RelayPushCursor(ctx)
	require.NoError(t, err)
	require.Equal(t, lastHeld, pos.Seq, "the cursor advances over the held rows")

	_, err = p.PublishPending(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{x, y}, r.publishedEvents(t),
		"the publishable row behind the held batch is framed on the next pass")
}
