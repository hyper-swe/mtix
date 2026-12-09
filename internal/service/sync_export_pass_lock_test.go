// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package service

import (
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// TestExportPass_PassHeldAcrossWholePass_SecondPassSkipsAndFirstRetires pins
// the pass lock (MTIX-130.20.5): it is held from before the request snapshot
// until after retirement, so a second pass that starts while the first builds
// outside sync.lock defers to its request and builds nothing. Two unlocked
// passes would share the single Active cutoff slot and one retire would fail
// with "export request cutoff changed". Releasing the lock early makes the
// second pass build, which fails this test.
func TestExportPass_PassHeldAcrossWholePass_SecondPassSkipsAndFirstRetires(t *testing.T) {
	dir := t.TempDir()
	store := pendingProcessStore(t, dir)
	pendingProcessNode(t, store, 1)
	first := NewSyncService(store, slog.Default(), pendingProcessClock)
	hook := newSlowMarshal()
	first.marshalExport = hook.marshal
	second := NewSyncService(store, slog.Default(), pendingProcessClock)
	secondBuilds := 0
	second.marshalExport = func(*sqlite.ExportData) ([]byte, error) { secondBuilds++; return nil, nil }

	done := runPassAsync(first, dir)
	hook.awaitEntered(t)

	require.NoError(t, second.AutoExport(context.Background(), dir), "a pass that finds another pass building defers")
	require.Zero(t, secondBuilds, "the second pass builds nothing while the first holds the pass lock")
	status, err := second.PendingExports(context.Background(), dir)
	require.NoError(t, err)
	require.NotZero(t, status.Count, "the deferred pass leaves the request pending")

	close(hook.release)
	awaitPass(t, done) // the first pass retired its cutoff without error

	// The deferred request is still pending (the skipped pass recorded it), and
	// the next pass publishes it and clears it.
	second.marshalExport = nil
	require.NoError(t, second.AutoExport(context.Background(), dir))
	status, err = second.PendingExports(context.Background(), dir)
	require.NoError(t, err)
	require.Zero(t, status.Count, "the next pass publishes the deferred request")
}
