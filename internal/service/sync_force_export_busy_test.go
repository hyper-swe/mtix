// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// forceExportFixture returns a service whose tasks.json holds TEST-1 and
// whose store then gains TEST-2, so a rewrite is visible in the file.
func forceExportFixture(t *testing.T) (*SyncService, string) {
	t.Helper()
	svc, dir := retryImportFixture(t)
	addForceExportNode(t, svc, 1)
	require.NoError(t, svc.ForceExport(context.Background(), dir))
	addForceExportNode(t, svc, 2)
	return svc, dir
}

func addForceExportNode(t *testing.T, svc *SyncService, seq int) {
	t.Helper()
	now := svc.clock()
	require.NoError(t, svc.store.CreateNode(context.Background(), &model.Node{
		ID: fmt.Sprintf("TEST-%d", seq), Project: "TEST", Seq: seq,
		Title: fmt.Sprintf("Force export task %d", seq), Status: model.StatusOpen,
		Priority: model.PriorityMedium, Weight: 1, NodeType: model.NodeTypeEpic,
		CreatedAt: now, UpdatedAt: now,
	}))
}

func readBoardFile(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "tasks.json"))
	require.NoError(t, err)
	return string(raw)
}

// TestForceExport_SyncLock_ReportsWhetherTheBoardWasWritten pins that an
// explicit rewrite never reports success for a skipped export: a lock that
// stays busy is an error after a bounded wait, a lock freed during the wait
// publishes, and a cancelled wait is reported as such (MTIX-342).
func TestForceExport_SyncLock_ReportsWhetherTheBoardWasWritten(t *testing.T) {
	tests := []struct {
		name        string
		releaseAt   int // the sleep after which the holder lets go; 0 = never
		cancelAt    int // the sleep that reports a cancelled context; 0 = never
		wantWritten bool
		wantErr     error
	}{
		{name: "lock free", releaseAt: -1, wantWritten: true},
		{name: "lock held for the whole wait", wantWritten: false},
		{name: "lock freed during the wait", releaseAt: 2, wantWritten: true},
		{name: "wait cancelled", cancelAt: 1, wantWritten: false, wantErr: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, dir := forceExportFixture(t)
			before := readBoardFile(t, dir)
			var lock *os.File
			if tt.releaseAt >= 0 {
				var err error
				lock, err = svc.acquireLock(dir, lockExclusive)
				require.NoError(t, err)
			}
			t.Cleanup(func() {
				if lock != nil {
					svc.releaseLock(lock)
				}
			})
			now, slept, sleeps := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC), time.Duration(0), 0
			svc.retryClock = func() time.Time { return now }
			svc.retrySleep = func(_ context.Context, delay time.Duration) error {
				sleeps++
				slept += delay
				now = now.Add(delay)
				if sleeps == tt.cancelAt {
					return context.Canceled
				}
				if sleeps == tt.releaseAt && lock != nil {
					svc.releaseLock(lock)
					lock = nil
				}
				return nil
			}

			err := svc.ForceExport(context.Background(), dir)

			after := readBoardFile(t, dir)
			if tt.wantWritten {
				require.NoError(t, err)
				require.NotEqual(t, before, after, "a reported success must have rewritten tasks.json")
				require.Contains(t, after, "TEST-2")
				return
			}
			require.Error(t, err, "a skipped export must not be reported as written")
			require.Equal(t, before, after, "nothing may be written while the lock is busy")
			if tt.wantErr != nil {
				require.True(t, errors.Is(err, tt.wantErr), "got %v", err)
			}
			require.LessOrEqual(t, slept, time.Minute, "the wait for the lock is bounded")
		})
	}
}
