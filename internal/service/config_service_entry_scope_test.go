// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// linkToDataFile lays out a file under .mtix/data and links the config entry
// to it, returning the config path, the data file and its content.
func linkToDataFile(t *testing.T) (cfg, dataFile, content string) {
	t.Helper()
	cfg, mtixDir, _ := confinementFixture(t)
	dataDir := filepath.Join(mtixDir, "data")
	require.NoError(t, os.MkdirAll(dataDir, 0o755))
	dataFile = filepath.Join(dataDir, "board.db")
	content = "keep"
	require.NoError(t, os.WriteFile(dataFile, []byte(content), 0o600))
	require.NoError(t, os.Symlink(filepath.Join("data", "board.db"), cfg))
	return cfg, dataFile, content
}

func requireDataFileUntouched(t *testing.T, dataFile, want string) {
	t.Helper()
	got, err := os.ReadFile(dataFile) //nolint:gosec // test path
	require.NoError(t, err)
	require.Equal(t, want, string(got), "the target is byte-identical")
	entries, err := os.ReadDir(filepath.Dir(dataFile))
	require.NoError(t, err)
	require.Len(t, entries, 1, "no temp file is left beside the target")
}

func TestWriteFileAtomic_LinkToFileUnderDataDir_RefusedAndUntouched(t *testing.T) {
	cfg, dataFile, content := linkToDataFile(t)

	err := writeFileAtomic(cfg, []byte("replaced"))

	require.ErrorIs(t, err, model.ErrInvalidInput)
	requireDataFileUntouched(t, dataFile, content)
}

func TestConfigService_LinkToFileUnderDataDir_RefusedOnLoadAndSet(t *testing.T) {
	cfg, dataFile, content := linkToDataFile(t)

	cs, err := NewConfigService(cfg)

	require.ErrorIs(t, err, model.ErrInvalidInput)
	require.Nil(t, cs)
	requireDataFileUntouched(t, dataFile, content)

	cs, err = NewConfigService("")
	require.NoError(t, err)
	cs.path = cfg
	_, err = cs.Set("agent.auto_claim", "true")
	require.ErrorIs(t, err, model.ErrInvalidInput)
	requireDataFileUntouched(t, dataFile, content)
}

func TestWriteFileAtomic_RefusedPath_ErrorNamesOperationAndPath(t *testing.T) {
	cfg, _, outsideDir := confinementFixture(t)
	target := filepath.Join(outsideDir, "victim.txt")
	require.NoError(t, os.WriteFile(target, []byte("keep"), 0o600))
	require.NoError(t, os.Symlink(target, cfg))

	err := writeFileAtomic(cfg, []byte("replaced"))

	require.ErrorIs(t, err, model.ErrInvalidInput)
	require.ErrorContains(t, err, "write config")
	require.ErrorContains(t, err, cfg)
}

func TestLoadFromFile_RefusedPath_ErrorNamesOperationAndPath(t *testing.T) {
	cfg, _, outsideDir := confinementFixture(t)
	target := filepath.Join(outsideDir, "other.yaml")
	require.NoError(t, os.WriteFile(target, []byte("prefix: X\n"), 0o600))
	require.NoError(t, os.Symlink(target, cfg))
	cs, err := NewConfigService("")
	require.NoError(t, err)

	err = cs.loadFromFile(cfg)

	require.ErrorIs(t, err, model.ErrInvalidInput)
	require.ErrorContains(t, err, "load config")
	require.ErrorContains(t, err, cfg)
}

// TestConfigService_LinkToSiblingFile_RefusedOnLoadAndSet pins that a config
// entry linked to any other file in the config directory is refused before any
// read or write, and that the sibling stays byte-identical.
func TestConfigService_LinkToSiblingFile_RefusedOnLoadAndSet(t *testing.T) {
	for _, sibling := range []string{"tasks.json", "secrets", "config.yml"} {
		t.Run(sibling, func(t *testing.T) {
			cfg, mtixDir, _ := confinementFixture(t)
			target := filepath.Join(mtixDir, sibling)
			require.NoError(t, os.WriteFile(target, []byte("prefix: KEEP\n"), 0o600))
			require.NoError(t, os.Symlink(sibling, cfg))

			cs, err := NewConfigService(cfg)
			require.ErrorIs(t, err, model.ErrInvalidInput)
			require.Nil(t, cs)

			cs, err = NewConfigService("")
			require.NoError(t, err)
			cs.path = cfg
			_, err = cs.Set("agent.auto_claim", "true")
			require.ErrorIs(t, err, model.ErrInvalidInput)
			require.ErrorIs(t, writeFileAtomic(cfg, []byte("replaced")), model.ErrInvalidInput)

			got, err := os.ReadFile(target) //nolint:gosec // test path
			require.NoError(t, err)
			require.Equal(t, "prefix: KEEP\n", string(got))
			entries, err := os.ReadDir(mtixDir)
			require.NoError(t, err)
			require.Len(t, entries, 2, "only the sibling and the link remain")
		})
	}
}

// TestNewConfigService_MissingConfigFile_ReturnsDefaults pins that a missing
// file passes through the wrapped read error as "no config yet".
func TestNewConfigService_MissingConfigFile_ReturnsDefaults(t *testing.T) {
	cfg, _, _ := confinementFixture(t)

	cs, err := NewConfigService(cfg)

	require.NoError(t, err)
	require.NotNil(t, cs)
}

func TestLoadFromFile_MissingFile_WrapsNotExist(t *testing.T) {
	cfg, _, _ := confinementFixture(t)
	cs, err := NewConfigService("")
	require.NoError(t, err)

	err = cs.loadFromFile(cfg)

	require.ErrorIs(t, err, fs.ErrNotExist)
	require.ErrorContains(t, err, "read config")
}
