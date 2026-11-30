// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// Tests how the relay commands report a held publish lock (FR-21 §6.2a
// item 7): doctor passes with the busy detail, relay tick prints the busy
// message and exits zero, and neither publishes while the lock is held.
package main

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/relay/publisher"
	"github.com/hyper-swe/mtix/internal/relay/tick"
	"github.com/hyper-swe/mtix/internal/sync/pushlock"
)

// holdPublishLock takes the per-store publish lock the way another
// process would, for the rest of the test.
func holdPublishLock(t *testing.T) {
	t.Helper()
	held, err := pushlock.AcquireNamed(app.mtixDir, tick.PublishLockName)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, held.Release()) })
}

func TestCheckRelayPublishing_LockHeldElsewhere_PassesWithBusyDetail(t *testing.T) {
	// The root is created before the relay is attached: a relay-only
	// store refuses a root create (MTIX-289.1.1).
	initTestApp(t)
	require.NoError(t, runCreate("Pending while locked", "", "", 3, "", "", "", "", ""))
	attachDiagnosticRelay(t, true)
	holdPublishLock(t)

	pass, detail := checkRelayPublishing(t.Context())

	require.True(t, pass, "a busy publisher is healthy, not a failure")
	require.Equal(t, "publishing (another publisher holds the publish lock)", detail)
	pos, err := app.store.RelayPushCursor(t.Context())
	require.NoError(t, err)
	require.Equal(t, uint64(1), pos.NextRS, "doctor must not publish while the lock is held")
}

func TestRelayTick_LockHeldElsewhere_PrintsBusyAndExitsZero(t *testing.T) {
	initTestApp(t)
	require.NoError(t, runCreate("Pending while locked", "", "", 3, "", "", "", "", ""))
	attachDiagnosticRelay(t, true)
	holdPublishLock(t)

	cmd := newRelayTickCmd()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetContext(t.Context())

	require.NoError(t, cmd.RunE(cmd, nil), "a busy lock is not a failed run")
	require.Contains(t, errOut.String(), "relay tick: "+publisher.ErrPublishBusy.Error())
	pos, err := app.store.RelayPushCursor(t.Context())
	require.NoError(t, err)
	require.Equal(t, uint64(1), pos.NextRS, "tick must not publish while the lock is held")
}
