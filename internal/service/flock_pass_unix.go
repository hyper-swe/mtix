// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package service

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// openExportPassLock takes data/export-pass.lock exclusively without blocking
// (MTIX-130.20.5). Contention is reported as a native busy error, which
// isSyncLockContention recognizes; releaseLock frees it.
func (s *SyncService) openExportPassLock(mtixDir string) (*os.File, error) {
	lockPath := filepath.Join(mtixDir, "data", exportPassLockName)
	// #nosec G703 -- caller selects the local project directory; fixed data/export-pass.lock has no board or hub path input.
	if err := os.MkdirAll(filepath.Dir(lockPath), 0755); err != nil {
		return nil, fmt.Errorf("create lock dir: %w", err)
	}
	// #nosec G703 -- caller-selected local project capability with fixed data/export-pass.lock.
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return nil, fmt.Errorf("open export pass lock: %w", err)
	}
	if flockErr := syscall.Flock(fileFd(f), syscall.LOCK_EX|syscall.LOCK_NB); flockErr != nil {
		if closeErr := f.Close(); closeErr != nil {
			s.logger.Error("failed to close export pass lock after flock failure", "error", closeErr)
		}
		return nil, fmt.Errorf("acquire export pass lock: %w", flockErr)
	}
	return f, nil
}
