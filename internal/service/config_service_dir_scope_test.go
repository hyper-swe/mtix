// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// changeConfigDir returns a hook that makes the config directory path refer to
// outsideDir. The original directory (and its contents) is kept at the
// returned path.
func changeConfigDir(t *testing.T, mtixDir, outsideDir string) (kept string, change func()) {
	t.Helper()
	kept = mtixDir + ".kept"
	return kept, func() {
		require.NoError(t, os.Rename(mtixDir, kept))
		require.NoError(t, os.Symlink(outsideDir, mtixDir))
	}
}

// TestWriteFileAtomic_Hardened_WritesOnlyToConfigDir pins that a config write
// stays in the config directory.
func TestWriteFileAtomic_Hardened_WritesOnlyToConfigDir(t *testing.T) {
	cfg, mtixDir, outsideDir := confinementFixture(t)
	require.NoError(t, os.WriteFile(cfg, []byte("old"), 0o600))
	kept, change := changeConfigDir(t, mtixDir, outsideDir)

	require.NoError(t, writeFileAtomicWithHooks(cfg, []byte("new"), &configHooks{afterOpen: change}))

	got, err := os.ReadFile(filepath.Join(kept, "config.yaml")) //nolint:gosec // test path
	require.NoError(t, err)
	require.Equal(t, "new", string(got), "the config directory received the write")
	entries, err := os.ReadDir(outsideDir)
	require.NoError(t, err)
	require.Empty(t, entries, "nothing is created outside the config directory")
	keptEntries, err := os.ReadDir(kept)
	require.NoError(t, err)
	require.Len(t, keptEntries, 1, "no temp file is left in the config directory")
}

// TestLoadFromFile_Hardened_ReadsOnlyFromConfigDir pins that a config read
// stays in the config directory.
func TestLoadFromFile_Hardened_ReadsOnlyFromConfigDir(t *testing.T) {
	cfg, mtixDir, outsideDir := confinementFixture(t)
	require.NoError(t, os.WriteFile(cfg, []byte("prefix: GOOD\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(outsideDir, "config.yaml"), []byte("prefix: OTHER\n"), 0o600))
	_, change := changeConfigDir(t, mtixDir, outsideDir)
	cs, err := NewConfigService("")
	require.NoError(t, err)

	require.NoError(t, cs.loadFromFileWithHooks(cfg, &configHooks{afterOpen: change}))

	require.Equal(t, "GOOD", cs.values["prefix"], "the value comes from the config directory")
}

// TestWriteFileAtomic_DirIdentityMismatch_RefusedAndUntouched pins that a write
// is refused, with nothing written, when the directory it opens is not the one
// the path checks resolved.
func TestWriteFileAtomic_DirIdentityMismatch_RefusedAndUntouched(t *testing.T) {
	cfg, mtixDir, outsideDir := confinementFixture(t)
	require.NoError(t, os.WriteFile(cfg, []byte("old"), 0o600))
	kept, change := changeConfigDir(t, mtixDir, outsideDir)

	err := writeFileAtomicWithHooks(cfg, []byte("new"), &configHooks{beforeOpen: change})

	require.ErrorIs(t, err, model.ErrInvalidInput)
	got, readErr := os.ReadFile(filepath.Join(kept, "config.yaml")) //nolint:gosec // test path
	require.NoError(t, readErr)
	require.Equal(t, "old", string(got), "the checked directory is unchanged")
	entries, readErr := os.ReadDir(outsideDir)
	require.NoError(t, readErr)
	require.Empty(t, entries, "nothing is created in the other directory")
}

// TestLoadFromFile_DirIdentityMismatch_Refused pins that a read is refused when
// the directory it opens is not the one the path checks resolved.
func TestLoadFromFile_DirIdentityMismatch_Refused(t *testing.T) {
	cfg, mtixDir, outsideDir := confinementFixture(t)
	require.NoError(t, os.WriteFile(cfg, []byte("prefix: GOOD\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(outsideDir, "config.yaml"), []byte("prefix: OTHER\n"), 0o600))
	_, change := changeConfigDir(t, mtixDir, outsideDir)
	cs, err := NewConfigService("")
	require.NoError(t, err)

	err = cs.loadFromFileWithHooks(cfg, &configHooks{beforeOpen: change})

	require.ErrorIs(t, err, model.ErrInvalidInput)
	require.NotEqual(t, "OTHER", cs.values["prefix"], "nothing is read from the other directory")
}
