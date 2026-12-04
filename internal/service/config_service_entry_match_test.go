// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// changeEntry returns a hook that changes the config entry to point at target.
func changeEntry(t *testing.T, cfg, target string) func() {
	t.Helper()
	return func() {
		require.NoError(t, os.Remove(cfg))
		require.NoError(t, os.Symlink(target, cfg))
	}
}

// TestLoadFromFile_EntryIsNotCheckedFile_Refused pins that a load refuses a
// changed entry and reads nothing from the other file.
func TestLoadFromFile_EntryIsNotCheckedFile_Refused(t *testing.T) {
	cfg, mtixDir, _ := confinementFixture(t)
	require.NoError(t, os.WriteFile(cfg, []byte("prefix: GOOD\n"), 0o600))
	dataDir := filepath.Join(mtixDir, "data")
	require.NoError(t, os.MkdirAll(dataDir, 0o755))
	dataFile := filepath.Join(dataDir, "board.db")
	require.NoError(t, os.WriteFile(dataFile, []byte("prefix: OTHER\n"), 0o600))
	hook := changeEntry(t, cfg, filepath.Join("data", "board.db"))
	cs, err := NewConfigService("")
	require.NoError(t, err)

	err = cs.loadFromFileWithHooks(cfg, &configHooks{afterOpen: hook})

	require.ErrorIs(t, err, model.ErrInvalidInput)
	require.ErrorContains(t, err, "load config")
	require.NotEqual(t, "OTHER", cs.values["prefix"], "nothing is read from the other file")
	got, err := os.ReadFile(dataFile) //nolint:gosec // test path
	require.NoError(t, err)
	require.Equal(t, "prefix: OTHER\n", string(got), "the other file is unchanged")
}

// TestLoadFromFile_EntryMatchesCheckedFile_Loads pins that a plain entry still
// loads with the entry check in place.
func TestLoadFromFile_EntryMatchesCheckedFile_Loads(t *testing.T) {
	cfg, _, _ := confinementFixture(t)
	require.NoError(t, os.WriteFile(cfg, []byte("prefix: GOOD\n"), 0o600))
	cs, err := NewConfigService("")
	require.NoError(t, err)

	require.NoError(t, cs.loadFromFileWithHooks(cfg, &configHooks{afterOpen: func() {}}))

	require.Equal(t, "GOOD", cs.values["prefix"])
}

// TestLoadFromFile_EntryOpenFails_ClassifiedByTarget pins how a failed open of
// a changed entry is classified: a missing target is reported as no file, an
// existing target is not.
func TestLoadFromFile_EntryOpenFails_ClassifiedByTarget(t *testing.T) {
	tests := []struct {
		name         string
		createTarget bool
		wantNotExist bool
	}{
		{"missing target is no file", false, true},
		{"existing target is not no file", true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, _, outsideDir := confinementFixture(t)
			require.NoError(t, os.WriteFile(cfg, []byte("prefix: GOOD\n"), 0o600))
			target := filepath.Join(outsideDir, "other.yaml")
			if tt.createTarget {
				require.NoError(t, os.WriteFile(target, []byte("prefix: OTHER\n"), 0o600))
			}
			cs, err := NewConfigService("")
			require.NoError(t, err)

			err = cs.loadFromFileWithHooks(cfg, &configHooks{afterOpen: changeEntry(t, cfg, target)})

			require.Error(t, err)
			require.Equal(t, tt.wantNotExist, errors.Is(err, fs.ErrNotExist))
			require.NotEqual(t, "OTHER", cs.values["prefix"], "nothing is read from the other file")
		})
	}
}
