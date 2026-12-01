// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestWriteFileAtomic_KeepsModeFollowsSymlinkLeavesNoTemp: the config write
// keeps the mode of the file it replaces (0600 stays 0600), writes through a
// config directory link that stays inside the project without replacing the
// link, and leaves no temp file behind.
func TestWriteFileAtomic_KeepsModeFollowsSymlinkLeavesNoTemp(t *testing.T) {
	proj, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	state := filepath.Join(proj, "state")
	require.NoError(t, os.Mkdir(state, 0o755))
	realPath := filepath.Join(state, "config.yaml")
	require.NoError(t, os.WriteFile(realPath, []byte("old"), 0o600))
	link := filepath.Join(proj, ".mtix")
	require.NoError(t, os.Symlink("state", link))

	require.NoError(t, writeFileAtomic(filepath.Join(link, "config.yaml"), []byte("new")))

	info, err := os.Lstat(link)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeSymlink, "the symlink is kept")
	got, err := os.ReadFile(realPath) //nolint:gosec // test path
	require.NoError(t, err)
	require.Equal(t, "new", string(got), "the target is rewritten")
	st, err := os.Stat(realPath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), st.Mode().Perm(), "the mode is kept")
	entries, err := os.ReadDir(state)
	require.NoError(t, err)
	require.Len(t, entries, 1, "no temp file remains")
	rootEntries, err := os.ReadDir(proj)
	require.NoError(t, err)
	require.Len(t, rootEntries, 2, "no temp file remains in the project root")

	fresh := filepath.Join(state, "fresh.yaml")
	require.NoError(t, writeFileAtomic(fresh, []byte("x")))
	st, err = os.Stat(fresh)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o644), st.Mode().Perm(), "a new file gets 0644")
}
