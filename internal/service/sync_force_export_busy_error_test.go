// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// TestForceExport_SyncLockBusy_ReturnsTheLockBusySentinel pins the contract
// the command relies on: a bounded wait no longer than the documented
// budget, a wrapped ErrExportLockBusy (itself a model.ErrConflict) naming
// the retry, and a durable pending export request left behind (MTIX-342).
func TestForceExport_SyncLockBusy_ReturnsTheLockBusySentinel(t *testing.T) {
	svc, dir := forceExportFixture(t)
	lock, err := svc.acquireLock(dir, lockExclusive)
	require.NoError(t, err)
	t.Cleanup(func() { svc.releaseLock(lock) })
	now, slept := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC), time.Duration(0)
	svc.retryClock = func() time.Time { return now }
	svc.retrySleep = func(_ context.Context, delay time.Duration) error {
		slept += delay
		now = now.Add(delay)
		return nil
	}

	err = svc.ForceExport(context.Background(), dir)

	require.ErrorIs(t, err, ErrExportLockBusy)
	require.ErrorIs(t, err, model.ErrConflict)
	require.Contains(t, err.Error(), "tasks.json was not rewritten")
	require.Contains(t, err.Error(), "sync lock is busy")
	require.Contains(t, err.Error(), "mtix sync --fix")
	require.Equal(t, forceExportLockRetryBudget, slept, "a held lock waits the whole budget, never longer")
	status, err := svc.PendingExports(context.Background(), dir)
	require.NoError(t, err)
	require.Equal(t, 1, status.Count, "the skipped rewrite stays recorded as a pending export request")
}

// TestForceExport_WrittenBoard_ReportsNoError pins the uncontended path.
func TestForceExport_WrittenBoard_ReportsNoError(t *testing.T) {
	svc, dir := forceExportFixture(t)
	require.NoError(t, svc.ForceExport(context.Background(), dir))
	require.Contains(t, readBoardFile(t, dir), "TEST-2")
}
