// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
)

// ErrExportLockBusy means an explicit rewrite of .mtix/tasks.json
// (mtix sync --fix, ForceExport) found the sync lock held by another process
// for the whole bounded wait, so tasks.json was NOT rewritten. It is a
// model.ErrConflict. A pending export request was recorded, and the caller
// must report the skip, never a success (MTIX-342, FR-15.3).
var ErrExportLockBusy = fmt.Errorf("tasks.json was not rewritten because the sync lock is busy; "+
	"wait for the other mtix command to finish, then run mtix sync --fix again: %w", model.ErrConflict)

// forceExportLockRetryBudget bounds how long an explicit rewrite waits for a
// busy sync lock before it gives up with ErrExportLockBusy. The wait uses the
// same injected retry clock and sleep as the automatic import, so it never
// blocks forever and a test spends no real time (MTIX-342).
const forceExportLockRetryBudget = 2 * time.Second

// acquireExportLock takes the exclusive sync lock for an export pass. An
// explicit rewrite (waitForExportLock) waits up to forceExportLockRetryBudget
// for another process to let go; every other pass makes one non-blocking
// attempt, because its caller defers to a pending export request instead.
func (s *SyncService) acquireExportLock(ctx context.Context, mtixDir string, mode contendedMode) (*os.File, error) {
	if mode != waitForExportLock {
		return s.acquireLock(mtixDir, lockExclusive)
	}
	return s.acquireLockWithin(ctx, mtixDir, forceExportLockRetryBudget, ErrExportLockBusy, "explicit export ownership")
}

// skippedExportLock returns what an export pass reports after it could not
// take the lock. An explicit rewrite records the pending request and returns
// ErrExportLockBusy for a lock that stayed busy (any other failure, such as a
// cancelled wait, is returned as it is), never a nil error. An automatic pass
// records its request when it has none yet and returns nil: its caller retries
// from that request (MTIX-130.19, MTIX-342).
func (s *SyncService) skippedExportLock(mtixDir string, mode contendedMode, lockErr error) error {
	if mode == waitForExportLock && !errors.Is(lockErr, ErrExportLockBusy) {
		return lockErr
	}
	if mode != exportRequestRecorded {
		if err := s.RequestExport(mtixDir); err != nil {
			return errors.Join(lockErr, fmt.Errorf("record pending export request: %w", err))
		}
	}
	if mode == waitForExportLock {
		s.logger.Debug("sync_export_lock_busy", "event", "sync_export_lock_busy", "error", lockErr)
		return ErrExportLockBusy
	}
	s.logger.Warn(contendedExportWarning, "error", lockErr)
	return nil
}
