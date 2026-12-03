// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// danglingEntryFixture makes a config entry that is a link to a file that does
// not exist (outside the config directory) and returns the entry path.
func danglingEntryFixture(t *testing.T) (cfg, outsideDir string) {
	t.Helper()
	cfg, _, outsideDir = confinementFixture(t)
	require.NoError(t, os.Symlink(filepath.Join(outsideDir, "missing.yaml"), cfg))
	return cfg, outsideDir
}

// TestLoadFromFile_EntryResolvesToNothing_IsNotExist pins that a config entry
// that resolves to nothing loads as no file, as ResolveConfigPath documents.
func TestLoadFromFile_EntryResolvesToNothing_IsNotExist(t *testing.T) {
	cfg, _ := danglingEntryFixture(t)
	cs, err := NewConfigService("")
	require.NoError(t, err)

	err = cs.loadFromFile(cfg)

	require.ErrorIs(t, err, fs.ErrNotExist)
}

// TestNewConfigService_EntryResolvesToNothing_GivesDefaults pins that the
// service still starts, with defaults, when the config entry resolves to nothing.
func TestNewConfigService_EntryResolvesToNothing_GivesDefaults(t *testing.T) {
	cfg, _ := danglingEntryFixture(t)

	cs, err := NewConfigService(cfg)

	require.NoError(t, err)
	require.NotNil(t, cs)
}

// TestWriteFileAtomic_EntryResolvesToNothing_ReplacesEntry pins that a write
// replaces an entry that resolves to nothing, and creates nothing beyond it.
func TestWriteFileAtomic_EntryResolvesToNothing_ReplacesEntry(t *testing.T) {
	cfg, outsideDir := danglingEntryFixture(t)

	require.NoError(t, writeFileAtomic(cfg, []byte("prefix: NEW\n")))

	info, err := os.Lstat(cfg)
	require.NoError(t, err)
	require.True(t, info.Mode().IsRegular(), "the entry is now a regular file")
	got, err := os.ReadFile(cfg) //nolint:gosec // test path
	require.NoError(t, err)
	require.Equal(t, "prefix: NEW\n", string(got))
	entries, err := os.ReadDir(outsideDir)
	require.NoError(t, err)
	require.Empty(t, entries, "nothing is created beyond the entry")
}
