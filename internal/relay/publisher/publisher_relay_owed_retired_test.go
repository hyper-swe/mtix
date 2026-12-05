// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher_test

import (
	"context"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/publisher"
	"github.com/stretchr/testify/require"
)

// Retired holds, the relay mirror of the push rules of MTIX-112.17.16.37
// (design r3 T5, audit r3 S3). A task deleted here before the journal held its
// creation is a task the teammate's copy of which stays live: the delete, and
// the task's other changes while it stays deleted, are never sent. An undeleted
// task sends its held edits. A task whose row is gone (purged) sends nothing.

// deleteHeldTask deletes PROJ-2 (the task with no logged creation) and returns
// the ids of its delete events.
func (r *rig) deleteHeldTask(t *testing.T) []string {
	t.Helper()
	return r.journaled(t, func() {
		require.NoError(t, r.store.DeleteNode(context.Background(), unloggedTask, false, "test-agent"))
	})
}

// TestPublisher_DeleteBeforeCreationLogged_NeverFramedEvenAfterPull: the edit
// and the delete of a task with no logged creation stay off the medium for
// good, also after the creation arrives and is framed.
func TestPublisher_DeleteBeforeCreationLogged_NeverFramedEvenAfterPull(t *testing.T) {
	r := newRig(t)
	h := r.newHeldEdit(t, 1)
	deletes := r.deleteHeldTask(t)
	p, err := publisher.New(r.config())
	require.NoError(t, err)
	r.converge(t, p)
	r.requireAbsent(t, append(append([]string{}, h.e...), deletes...), "the task has no logged creation")

	h.relog()
	r.converge(t, p)
	require.Len(t, r.medium(t).find(h.tc), 1, "the pulled creation is framed")
	r.requireAbsent(t, append(append([]string{}, h.e...), deletes...), "the delete was made before the creation was logged")
}

// TestPublisher_DeleteBeforeCreationLogged_UndeleteReleasesEdits: undeleting
// the task releases its held edits after its creation; the delete made before
// the creation was logged is still never sent.
func TestPublisher_DeleteBeforeCreationLogged_UndeleteReleasesEdits(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	h := r.newHeldEdit(t, 1)
	deletes := r.deleteHeldTask(t)
	p, err := publisher.New(r.config())
	require.NoError(t, err)
	r.converge(t, p)
	h.relog()
	r.converge(t, p)
	r.requireAbsent(t, h.e, "the task is deleted here")

	require.NoError(t, r.store.UndeleteNode(ctx, unloggedTask))
	r.converge(t, p)
	m := r.medium(t)
	require.Len(t, m.find(h.e[0]), 1, "the undeleted task sends its held edit once")
	require.Greater(t, m.find(h.e[0])[0].flat, m.find(h.tc)[0].flat, "after its creation")
	r.requireAbsent(t, deletes, "the delete made before the creation was logged")
}

// TestPublisher_PurgedTaskNeverFramed: a task whose row is gone (mtix gc
// purged it) sends nothing. With no creation in the journal ahead of an edit
// the edit is owed, and a task with no row is retired through the same gone
// rule as push (audit r3 S3), whether or not its creation arrives later.
func TestPublisher_PurgedTaskNeverFramed(t *testing.T) {
	for _, creationArrives := range []bool{false, true} {
		name := map[bool]string{false: "creation never arrives", true: "creation arrives after the purge"}[creationArrives]
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			ctx := context.Background()
			h := r.newHeldEdit(t, 1)
			deletes := r.deleteHeldTask(t)
			p, err := publisher.New(r.config())
			require.NoError(t, err)
			r.converge(t, p)
			_, err = r.store.WriteDB().ExecContext(ctx, `DELETE FROM nodes WHERE id = ?`, unloggedTask)
			require.NoError(t, err, "purge the task row")
			if creationArrives {
				h.relog()
			}
			r.converge(t, p)
			r.requireAbsent(t, append(append([]string{}, h.e...), deletes...), "the task is purged")
		})
	}
}
