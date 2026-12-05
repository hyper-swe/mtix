// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher_test

import (
	"context"
	"errors"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/publisher"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/stretchr/testify/require"
)

// TestAdoption_ReleasingAndRetiredRowsExcludedFromJournalPart is audit r3 S2
// (the item 3 wording): the publish sequence the restart compares is the
// recorded release run, then the journal rows after the cursor that are not
// owed in ANY state (held, releasing or retired). A releasing row is in the
// run part already, and a retired row was never published, so counting either
// in the journal part would expect a record that is not on the medium, or one
// twice, and refuse the restart with RELAY_PEER_ID_CONFLICT.
//
// Audit r3 lists this as compile-red (it assumed a unit test of the verifier
// against a fake journal). It is written here against the real store and the
// real restart instead, so it fails by behaviour on main and needs no new
// symbol: the journal holds, after the cursor, the edit and delete of a task
// deleted before its creation was logged (retired) and the edit of a second
// task whose creation arrives (a release run), killed before the commit.
func TestAdoption_ReleasingAndRetiredRowsExcludedFromJournalPart(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	x := r.task(t, loggedTask, "")
	r.task(t, unloggedTask, "")
	retiredEdit := r.edit(t, unloggedTask, "edit a")
	relogRetired := r.unlog(t, unloggedTask)
	retiredDelete := r.deleteHeldTask(t)

	r.task(t, "PROJ-3", "")
	releasedEdit := r.edit(t, "PROJ-3", "edit b")
	relogReleased := r.unlog(t, "PROJ-3")

	p, err := publisher.New(r.config())
	require.NoError(t, err)
	_, err = p.PublishPending(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{x}, r.publishedEvents(t), "both tasks have no logged creation: their events are owed")

	relogRetired()
	relogReleased()
	cj := &crashJournal{Journal: r.store, failCommitAt: 1}
	cfg := r.config()
	cfg.Journal = cj
	killed, err := publisher.New(cfg)
	require.NoError(t, err)
	for i := 0; i < 4 && !errors.Is(err, errSimulatedKill); i++ {
		_, err = killed.PublishPending(ctx)
	}
	require.Equal(t, 1, cj.commits, "the kill left the release of the second edit uncommitted")

	restarted := r.restart(t, r.config())
	for i := 0; i < 4; i++ {
		_, err = restarted.PublishPending(ctx)
		require.NoError(t, err, "the restart adopts the publish sequence")
		require.NotErrorIs(t, err, segment.ErrPeerIDConflict)
	}
	m := r.medium(t)
	for _, id := range releasedEdit {
		require.Len(t, m.find(id), 1, "the released edit %s is on the medium exactly once", id)
	}
	r.requireAbsent(t, append(append([]string{}, retiredEdit...), retiredDelete...), "retired: deleted before its creation was logged")
}
