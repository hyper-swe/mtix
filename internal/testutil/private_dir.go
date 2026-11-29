// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package testutil

import (
	"os"
	"testing"
)

// privateDirMode is the owner-only mode the executable trust checks accept.
const privateDirMode os.FileMode = 0o700

// PrivateTempDir returns a fresh t.TempDir() forced to mode 0700 (MTIX-254.1).
//
// t.TempDir() creates a per-test parent directory with mode 0700 (MkdirTemp)
// and, inside it, a numbered leaf directory whose mode follows the process
// umask. Under umask 0002 that leaf is group-writable and the production
// executable trust check (owner, mode and ancestry) rejects any executable
// or trusted file placed in it. Only the leaf needs the chmod, because the
// parent is already private. Tests that write such a file and then run a
// trust, ownership or mode check MUST use this helper instead of
// t.TempDir(). The production trust check is never relaxed; only the test
// directory is made private. Fails the test if the chmod fails.
func PrivateTempDir(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, privateDirMode); err != nil {
		t.Fatalf("PrivateTempDir: chmod %s to %#o: %v", dir, privateDirMode, err)
	}
	return dir
}
