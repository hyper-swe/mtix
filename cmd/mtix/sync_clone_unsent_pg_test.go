// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/postgres/transport"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// Real-Postgres tests of edits and links of a task that was never sent
// (MTIX-112.17.16.30), through a real push and a real clone. Gated on
// MTIX_PG_TEST_DSN.

// unsentBoard makes, on the current replica, TEST-1 and TEST-3 with a creation
// in the sync log and TEST-2 without one, then edits TEST-2 and links it both
// ways. It returns the pending events: two creations, the edit, a link to
// TEST-2 and a link from it.
func unsentBoard(t *testing.T) []*model.SyncEvent {
	t.Helper()
	for _, title := range []string{"first", "unsent", "third"} {
		require.NoError(t, runCreate(title, "", "", 3, "", "", "", "", ""))
	}
	unlogTask(t, "TEST-2")
	require.NoError(t, runUpdate("TEST-2", "unsent, edited", "", "", "", 0, "", ""))
	require.NoError(t, runDepAdd("TEST-1", "TEST-2", "related"))
	require.NoError(t, runDepAdd("TEST-2", "TEST-3", "related"))
	events, err := readPendingBatch(context.Background(), app.store, 100)
	require.NoError(t, err)
	require.Len(t, events, 5)
	return events
}

// cloneHere makes a new replica of agent-b as app and clones the hub into it.
func cloneHere(t *testing.T) (stdout, stderr string) {
	t.Helper()
	t.Setenv(sqlite.AuthorIDEnv, "agent-b")
	initTestApp(t)
	var out, errOut bytes.Buffer
	err := runSyncClone(context.Background(), &out, &errOut, nil, transport.Options{InsecureTLS: true}, false, 2)
	require.NoError(t, err, errOut.String())
	return out.String(), errOut.String()
}

// TestRunSyncClone_RealHub_UnsentTaskEditedAndLinked_CloneIsClean is a proof,
// not a regression test: it passed before MTIX-112.17.16.30, because push
// already held these events (MTIX-112.17.16.37). It shows on a real hub that an
// edit and links of an unsent task reach neither the hub nor a clone, and that
// the pusher is told the task and the route.
func TestRunSyncClone_RealHub_UnsentTaskEditedAndLinked_CloneIsClean(t *testing.T) {
	pool := openCmdHub(t)
	ctx := context.Background()
	t.Setenv(sqlite.AuthorIDEnv, "agent-a")
	initTestApp(t)
	unsentBoard(t)
	var pushErr bytes.Buffer

	_, err := pushLoop(ctx, &pushErr, pool, app.store)

	require.NoError(t, err, pushErr.String())
	require.Len(t, unloggedHolds(t), 3, "the edit and both links are held")
	require.Contains(t, pushErr.String(), "See mtix sync doctor")
	held := findCheck(t, appendHeldPushCheck(ctx, DoctorReport{OverallPass: true}, app.store), unloggedCheckName)
	require.False(t, held.Pass)
	require.Contains(t, held.Fix, "for TEST-2: run mtix show TEST-2 --json")

	stdout, stderr := cloneHere(t)

	require.Empty(t, quarantined(t), stderr)
	require.NotContains(t, stdout, "quarantined")
	for _, id := range []string{"TEST-1", "TEST-3"} {
		_, err := app.store.GetNode(ctx, id)
		require.NoError(t, err, "the clone holds %s", id)
	}
	_, err = app.store.GetNode(ctx, "TEST-2")
	require.ErrorIs(t, err, model.ErrNotFound)
}

// TestRunSyncClone_RealHub_OldClientSentUnsentTaskEvents_RouteClearsDoctor: the
// hub already holds the edit and the links of an unsent task, pushed by a
// client that did not hold them. The clone completes, quarantines the three and
// names what each lacks. Then the owner follows the printed route and pushes,
// the clone pulls the re-created task, and only the acknowledgement makes the
// clone's doctor check pass: the old events never apply to the new task.
func TestRunSyncClone_RealHub_OldClientSentUnsentTaskEvents_RouteClearsDoctor(t *testing.T) {
	pool := openCmdHub(t)
	ctx := context.Background()
	t.Setenv(sqlite.AuthorIDEnv, "agent-a")
	initTestApp(t)
	owner := unsentBoard(t)
	_, err := pool.PushEventsResult(ctx, owner) // an old client: no hold
	require.NoError(t, err)
	ownerApp := app

	stdout, stderr := cloneHere(t)

	require.Contains(t, stdout, "3 orphaned events quarantined (a task each needs does not exist here)")
	require.Len(t, quarantined(t), 3)
	orphans := 0
	for _, e := range owner {
		switch {
		case e.OpType == model.OpLinkDep && e.NodeID == "TEST-1":
			require.Contains(t, lineNaming(t, stderr, e), `its target "TEST-2" does not exist in this clone`)
		case e.NodeID == "TEST-2":
			require.Contains(t, lineNaming(t, stderr, e), "its task does not exist in this clone")
		default:
			continue
		}
		orphans++
	}
	require.Equal(t, 3, orphans)
	ok, detail := checkQuarantinedEvents(ctx, app.store)
	require.False(t, ok)
	require.Contains(t, detail, "cannot tell them apart")

	// The owner's replica: re-create the task, delete the old one, push.
	cloneApp := app
	app = ownerApp
	t.Setenv(sqlite.AuthorIDEnv, "agent-a")
	require.NoError(t, runCreate("unsent, edited", "", "", 3, "", "", "", "", ""))
	require.NoError(t, runDelete("TEST-2", true))
	var pushErr bytes.Buffer
	_, pushFailed := pushLoop(ctx, &pushErr, pool, app.store)
	app = cloneApp
	t.Setenv(sqlite.AuthorIDEnv, "agent-b")
	require.NoError(t, pushFailed, pushErr.String())

	// The clone: the new task arrives, the old events stay until acknowledged.
	var out, errOut bytes.Buffer
	require.NoError(t, runSyncPull(ctx, &out, &errOut, nil, transport.Options{InsecureTLS: true}, 100), errOut.String())
	recreated, err := app.store.GetNode(ctx, "TEST-4")
	require.NoError(t, err)
	require.Equal(t, "unsent, edited", recreated.Title)
	require.Len(t, quarantined(t), 3, "the repair alone clears no row")
	ok, _ = checkQuarantinedEvents(ctx, app.store)
	require.False(t, ok)
	for id := range quarantined(t) {
		require.NoError(t, runSyncQuarantineAcknowledgeHandle(ctx, &out, service.QuarantineHandle(id), "re-created as TEST-4"),
			format.EventID(id))
	}
	ok, detail = checkQuarantinedEvents(ctx, app.store)
	require.True(t, ok, detail)
}
