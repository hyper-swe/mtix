// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/store/postgres/transport"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// TestRunSyncPull_RealHub_OldClientSentUnsentTaskEvents_RouteClearsDoctor is the
// pull's side of the clone test of MTIX-112.17.16.30, on a real hub
// (MTIX-112.17.16.54, gated on MTIX_PG_TEST_DSN): a peer pulls the edit and the
// links of a task that was never sent, the owner follows the printed route, the
// peer pulls the re-created task, and the acknowledgement clears the check.
func TestRunSyncPull_RealHub_OldClientSentUnsentTaskEvents_RouteClearsDoctor(t *testing.T) {
	pool := openCmdHub(t)
	ctx := context.Background()
	t.Setenv(sqlite.AuthorIDEnv, "agent-a")
	initTestApp(t)
	_, err := pool.PushEventsResult(ctx, unsentBoard(t)) // an old client: no hold
	require.NoError(t, err)
	ownerApp := app
	pull := func() {
		var out, errOut bytes.Buffer
		require.NoError(t, runSyncPull(ctx, &out, &errOut, nil, transport.Options{InsecureTLS: true}, 100), errOut.String())
	}

	t.Setenv(sqlite.AuthorIDEnv, "agent-b")
	initTestApp(t)
	pull()

	require.Len(t, quarantined(t), 3)
	check := doctorQuarantine(t)
	require.False(t, check.Pass)
	require.Contains(t, check.Detail, "(3 of them pulled events that need a task missing here)")
	require.Contains(t, check.Fix, "(3 eligible unacknowledged;")

	peerApp := app
	app = ownerApp
	t.Setenv(sqlite.AuthorIDEnv, "agent-a")
	require.NoError(t, runCreate("unsent, edited", "", "", 3, "", "", "", "", ""))
	require.NoError(t, runDelete("TEST-2", true))
	var pushErr bytes.Buffer
	_, pushFailed := pushLoop(ctx, &pushErr, pool, app.store)
	app = peerApp
	t.Setenv(sqlite.AuthorIDEnv, "agent-b")
	require.NoError(t, pushFailed, pushErr.String())
	pull()

	recreated, err := app.store.GetNode(ctx, "TEST-4")
	require.NoError(t, err)
	require.Equal(t, "unsent, edited", recreated.Title)
	require.Len(t, quarantined(t), 3, "the repair alone clears no row")
	acknowledgeAll(t, "re-created as TEST-4")
	pull()
	check = doctorQuarantine(t)
	require.True(t, check.Pass, check.Detail)
}
