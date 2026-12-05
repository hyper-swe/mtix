// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher_test

import (
	"context"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/publisher"
	"github.com/stretchr/testify/require"
)

// The release of held relay events is decided on every tick, not only when a
// pass frames a matching event (design r3 section 1, T8b): a change that
// moves no event of its own through the publisher still releases what it
// unblocks by the next tick at the latest.

// TestPublisher_UndeleteOfDescendantAndReparent_ReleasedByNextTick is design
// r3 T8b. Three changes that frame no matching event, each followed by one
// tick: the undelete of a descendant task, a reparent that changes the lines
// of a held event, and a child created under a task whose creation is not
// framed yet (the progressive set: the child's creation and its edits go out
// in the same run, in order).
func TestPublisher_UndeleteOfDescendantAndReparent_ReleasedByNextTick(t *testing.T) {
	ctx := context.Background()

	t.Run("undelete of a descendant", func(t *testing.T) {
		r := newRig(t)
		r.task(t, "PROJ-1", "")
		kc := r.task(t, "PROJ-1.1", "PROJ-1")
		e := r.edit(t, "PROJ-1.1", "edit a")
		relog := r.unlog(t, "PROJ-1.1")
		deletes := r.journaled(t, func() {
			require.NoError(t, r.store.DeleteNode(ctx, "PROJ-1.1", false, "test-agent"))
		})
		p, err := publisher.New(r.config())
		require.NoError(t, err)
		r.converge(t, p)
		relog()
		r.converge(t, p)
		r.requireAbsent(t, append(append([]string{}, e...), deletes...), "the descendant is deleted here")

		require.NoError(t, r.store.UndeleteNode(ctx, "PROJ-1.1"))
		_, err = p.PublishPending(ctx)
		require.NoError(t, err)
		r.requireReleasedOnceAfter(t, kc, e)
	})

	t.Run("reparent that changes the lines", func(t *testing.T) {
		r := newRig(t)
		r.task(t, "PROJ-1", "")
		r.task(t, "PROJ-2", "")
		cc := r.task(t, "PROJ-2.1", "PROJ-2")
		e := r.edit(t, "PROJ-2.1", "edit a")
		r.unlog(t, "PROJ-2") // the parent has no logged creation: everything below it is held
		p, err := publisher.New(r.config())
		require.NoError(t, err)
		r.converge(t, p)
		r.requireAbsent(t, append([]string{cc}, e...), "the child hangs under a task with no logged creation")

		_, err = r.store.WriteDB().ExecContext(ctx,
			`UPDATE nodes SET parent_id = 'PROJ-1', depth = 1 WHERE id = 'PROJ-2.1'`)
		require.NoError(t, err)
		_, err = p.PublishPending(ctx)
		require.NoError(t, err)
		m := r.medium(t)
		for _, id := range append([]string{cc}, e...) {
			require.Len(t, m.find(id), 1, "event %s is released once by the next tick", id)
		}
		require.Less(t, m.find(cc)[0].flat, m.find(e[0])[0].flat, "the creation goes out before its edit")
	})

	t.Run("child created under an owed root goes out with its edits in one run", func(t *testing.T) {
		r := newRig(t)
		x := r.task(t, "PROJ-1", "")
		root := r.task(t, "PROJ-2", "")
		child := r.task(t, "PROJ-2.1", "PROJ-2")
		edits := r.edit(t, "PROJ-2.1", "edit a")
		relog := r.unlog(t, "PROJ-2")
		p, err := publisher.New(r.config())
		require.NoError(t, err)
		r.converge(t, p)
		require.Equal(t, []string{x}, r.publishedEvents(t), "the child and its edits wait for their root")

		relog()
		r.converge(t, p)
		held := append([]string{child}, edits...)
		r.requireReleasedOnceAfter(t, root, held)
		m := r.medium(t)
		require.Equal(t, m.find(child)[0].segment, m.find(edits[0])[0].segment,
			"the child's creation and its edits are one release run")
	})
}
