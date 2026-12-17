// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/postgres/transport"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// Pulled events of a task that was never sent (MTIX-112.17.16.54). A pull
// quarantines them as a clone does (MTIX-95.37.1, MTIX-112.17.16.30), and they
// get the same route out: the doctor names the causes and the steps, and the
// acknowledgement, last, records that they stay unapplied here. It never stops
// the retry: a creation that arrives later still gets them applied.

// doctorQuarantine returns the doctor's quarantine check of the current replica.
func doctorQuarantine(t *testing.T) DoctorCheck {
	t.Helper()
	return findCheck(t, appendQuarantineCheck(context.Background(), DoctorReport{OverallPass: true}, app.store), quarantineCheckName)
}

// pullFrom pulls a hub that holds events into the current replica and then
// retries its quarantine, as `mtix sync pull` does.
func pullFrom(t *testing.T, events []*model.SyncEvent) {
	t.Helper()
	ctx := context.Background()
	var stderr bytes.Buffer
	_, _, err := pullLoop(ctx, testIngest(&stderr), &fakeLateHub{pullEvents: events}, app.store, transport.PullCursor{}, 1000)
	require.NoError(t, err, stderr.String())
	_, err = retryQuarantinedEvents(ctx, testIngest(&stderr), app.store, 100)
	require.NoError(t, err, stderr.String())
}

// acknowledgeAll acknowledges every quarantined event by its handle.
func acknowledgeAll(t *testing.T, reason string) {
	t.Helper()
	for id := range quarantined(t) {
		require.NoError(t, runSyncQuarantineAcknowledgeHandle(context.Background(), &bytes.Buffer{}, service.QuarantineHandle(id), reason),
			format.EventID(id))
	}
}

// TestPull_UnsentTaskEvents_RouteThenAcknowledgeClearsDoctor: the hub holds an
// edit and two links of a task that was never sent, and a peer pulls them. The
// doctor names the causes and the steps in the order it uses for a clone. The
// owner re-creates the task, the peer pulls it, and the old events stay, since
// they carry the old uid. Only their acknowledgement makes the check pass.
func TestPull_UnsentTaskEvents_RouteThenAcknowledgeClearsDoctor(t *testing.T) {
	t.Setenv(sqlite.AuthorIDEnv, "agent-a")
	initTestApp(t)
	hub := unsentBoard(t)
	ownerApp := app
	require.Len(t, freshPeerPull(t, hub), 3, "the edit and both links")
	peerApp := app

	check := doctorQuarantine(t)

	require.False(t, check.Pass)
	last := -1
	for _, step := range []string{
		"(3 of them pulled events that need a task missing here)",
		"cannot tell them apart",
		"a number the hub renumbered",
		"never sent",
		"First run mtix sync push on the replica that made the task and mtix sync pull here, and look again",
		"take the topmost missing task: when the event is a creation, that is the parent of its task",
		"when its reason contains 'depends on a quarantined create', take the creation the reason names by its event id: " +
			"the missing task is the parent of the task of that creation",
		"a task below it may have been sent, so do not start with that one",
		"If that replica has no such task, or this replica has it under another number, nothing is to be repaired",
		"Only if that replica has it and this replica still does not: on that replica, " +
			unloggedRoute(sqlite.UnloggedSubject{NodeID: "<task>", ParentID: "<its parent, if it has one>"}),
		"then run mtix sync push there and mtix sync pull here. Only after that, accept each event as unapplied here",
		"mtix sync quarantine acknowledge",
	} {
		at := strings.Index(check.Detail, step)
		require.Greater(t, at, last, "missing or out of order: %q in %s", step, check.Detail)
		last = at
	}
	require.True(t, strings.HasPrefix(check.Fix, "for an event that needs a task missing here, only after"), check.Fix)
	require.Contains(t, check.Fix, "mtix sync quarantine acknowledge --handle ")

	// The owner follows the route.
	app = ownerApp
	t.Setenv(sqlite.AuthorIDEnv, "agent-a")
	require.NoError(t, runCreate("unsent, edited", "", "", 3, "", "", "", "", ""))
	require.NoError(t, runDelete("TEST-2", true))
	pending, err := readPendingBatch(context.Background(), app.store, 100)
	require.NoError(t, err)
	var recreated []*model.SyncEvent
	for _, e := range pending {
		if e.OpType == model.OpCreateNode && e.NodeID == "TEST-4" {
			recreated = append(recreated, e)
		}
	}
	require.Len(t, recreated, 1)
	app = peerApp
	t.Setenv(sqlite.AuthorIDEnv, "agent-b")

	pullFrom(t, append(hub, recreated...))

	node, err := app.store.GetNode(context.Background(), "TEST-4")
	require.NoError(t, err)
	require.Equal(t, "unsent, edited", node.Title)
	require.Len(t, quarantined(t), 3, "the repair alone clears no row")
	require.False(t, doctorQuarantine(t).Pass)

	acknowledgeAll(t, "re-created as TEST-4")

	check = doctorQuarantine(t)
	require.True(t, check.Pass, check.Detail)
	require.Len(t, quarantined(t), 3, "acknowledged events stay retained")
}

// TestPull_AcknowledgedEvent_CreationArrivesLater_StillApplied: the
// acknowledgement records a decision and never stops the retry. The creation
// that was only late arrives after it, and the event applies and leaves the
// quarantine.
func TestPull_AcknowledgedEvent_CreationArrivesLater_StillApplied(t *testing.T) {
	tests := []struct {
		name string
		// events returns what the hub holds first, the late creation and the
		// event that needs it.
		events  func(t *testing.T) (first []*model.SyncEvent, late, held *model.SyncEvent)
		applied func(t *testing.T, held *model.SyncEvent)
	}{
		{"link whose target comes later", func(t *testing.T) ([]*model.SyncEvent, *model.SyncEvent, *model.SyncEvent) {
			from, target, link := linkDepEvents(t)
			return []*model.SyncEvent{from}, target, link
		}, requireDependencyApplied},
		{"edit whose task comes later", func(t *testing.T) ([]*model.SyncEvent, *model.SyncEvent, *model.SyncEvent) {
			t.Setenv(sqlite.AuthorIDEnv, "agent-a")
			initTestApp(t)
			require.NoError(t, runCreate("late", "", "", 3, "", "", "", "", ""))
			require.NoError(t, runUpdate("TEST-1", "late, edited", "", "", "", 0, "", ""))
			events, err := readPendingBatch(context.Background(), app.store, 100)
			require.NoError(t, err)
			require.Len(t, events, 2)
			return nil, events[0], events[1]
		}, func(t *testing.T, _ *model.SyncEvent) {
			node, err := app.store.GetNode(context.Background(), "TEST-1")
			require.NoError(t, err)
			require.Equal(t, "late, edited", node.Title, "the acknowledged edit is applied")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first, late, held := tt.events(t)
			hub := append(append([]*model.SyncEvent{}, first...), held)
			require.Len(t, freshPeerPull(t, hub), 1)
			acknowledgeAll(t, "looked up, accepted as unapplied")
			require.True(t, doctorQuarantine(t).Pass)

			pullFrom(t, append(hub, late))

			require.Empty(t, quarantined(t), "the event applied and left the quarantine")
			tt.applied(t, held)
		})
	}
}

// TestDoctorQuarantine_CloneAndPulledOrphans_StepsOnce: with both kinds in the
// quarantine the steps are printed once, for the clone orphans, and the pulled
// events point to them. The fix names the general condition.
func TestDoctorQuarantine_CloneAndPulledOrphans_StepsOnce(t *testing.T) {
	initTestApp(t)
	ctx := context.Background()
	from, _, link := linkDepEvents(t)
	require.NoError(t, applyBatch(ctx, testIngest(nil), app.store, []*model.SyncEvent{from, link}))
	pulled := *link
	pulled.EventID = "0193fb00-0000-7000-8000-00000000aaaa"
	_, err := applyPullBatch(ctx, testIngest(nil), app.store, quarantineSourcePull, []*model.SyncEvent{&pulled})
	require.NoError(t, err)

	check := doctorQuarantine(t)

	require.Contains(t, check.Detail, "(1 of them clone orphans)")
	require.Contains(t, check.Detail, "(1 of them pulled events that need a task missing here): take the same steps")
	require.Equal(t, 1, strings.Count(check.Detail, "take the topmost missing task"))
	require.True(t, strings.HasPrefix(check.Fix, "for an event that needs a task missing here, only after"), check.Fix)
	require.Contains(t, check.Fix, "(2 eligible unacknowledged;")
}

// TestPull_EventRefusedByConfiguredJump_NotAcknowledged: the clock bound of this
// replica's config is the one the acknowledgement and the doctor judge by, as
// the pull does. The task of the edit is missing too, and that changes nothing.
func TestPull_EventRefusedByConfiguredJump_NotAcknowledged(t *testing.T) {
	initTestApp(t)
	from, _, link := linkDepEvents(t)
	_, err := app.configSvc.Set("sync.max_lamport_jump", "1000")
	require.NoError(t, err)
	link.LamportClock = 1_000_000
	in := testIngest(nil)
	in.maxJump = app.configSvc.MaxLamportJump()
	require.Equal(t, int64(1000), in.maxJump)
	_, err = applyPullBatch(context.Background(), in, app.store, quarantineSourcePull, []*model.SyncEvent{from, link})
	require.NoError(t, err)
	require.Len(t, quarantined(t), 1)

	err = runSyncQuarantineAcknowledge(context.Background(), &bytes.Buffer{}, link.EventID, "reviewed")

	require.ErrorIs(t, err, model.ErrInvalidInput)
	check := doctorQuarantine(t)
	require.False(t, check.Pass)
	require.Empty(t, check.Fix)
	require.NotContains(t, check.Detail, "need a task missing here")
}
