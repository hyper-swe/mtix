// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package testutil_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/testutil"
)

// TestPrivateTempDir_AnyUmask_ReturnsOwnerOnlyDirectory pins MTIX-254.1: the
// directory is 0700 whatever umask the test process runs under.
func TestPrivateTempDir_AnyUmask_ReturnsOwnerOnlyDirectory(t *testing.T) {
	tests := []struct {
		name  string
		umask int
	}{
		{"umask 0022", 0o022},
		{"umask 0002", 0o002},
		{"umask 0000", 0o000},
		{"umask 0077", 0o077},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Not parallel: umask is process-wide.
			old := syscall.Umask(tt.umask)
			t.Cleanup(func() { syscall.Umask(old) })

			dir := testutil.PrivateTempDir(t)

			info, err := os.Stat(dir)
			require.NoError(t, err)
			require.True(t, info.IsDir())
			require.Equal(t, os.FileMode(0o700), info.Mode().Perm())

			child := filepath.Join(dir, "probe")
			require.NoError(t, os.WriteFile(child, []byte("x"), 0o700))
			require.NoError(t, os.Remove(child))
		})
	}
}
