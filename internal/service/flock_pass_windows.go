// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package service

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// openExportPassLock takes data/export-pass.lock exclusively without blocking
// (MTIX-130.20.5), the Windows form of the sync lock's native byte-range lock.
func (s *SyncService) openExportPassLock(mtixDir string) (*os.File, error) {
	lockPath := filepath.Join(mtixDir, "data", exportPassLockName)
	if err := os.MkdirAll(filepath.Dir(lockPath), 0755); err != nil {
		return nil, fmt.Errorf("create lock dir: %w", err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return nil, fmt.Errorf("open export pass lock: %w", err)
	}
	flags := uint32(windows.LOCKFILE_FAIL_IMMEDIATELY | windows.LOCKFILE_EXCLUSIVE_LOCK)
	if err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &windows.Overlapped{}); err != nil {
		if closeErr := f.Close(); closeErr != nil {
			s.logger.Error("close export pass lock", "error", closeErr)
		}
		return nil, fmt.Errorf("acquire export pass lock: %w", err)
	}
	return f, nil
}
