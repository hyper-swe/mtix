// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"os"
)

// exportPassLockName is the file under .mtix/data that keeps two export passes
// from sharing the request snapshot while one builds outside sync.lock
// (MTIX-130.20.5).
const exportPassLockName = "export-pass.lock"

// acquireExportPassLock takes the exclusive pass lock. An explicit rewrite
// (waitForExportLock) waits up to forceExportLockRetryBudget, every other pass
// makes one non-blocking attempt, the same rule as the sync lock.
func (s *SyncService) acquireExportPassLock(ctx context.Context, mtixDir string, mode contendedMode) (*os.File, error) {
	try := func() (*os.File, error) { return s.openExportPassLock(mtixDir) }
	if mode != waitForExportLock {
		return try()
	}
	return s.acquireWithin(ctx, forceExportLockRetryBudget, ErrExportLockBusy, "explicit export ownership", try)
}
