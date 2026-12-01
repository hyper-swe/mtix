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

// confinementFixture lays out <root>/.mtix and <root>/outside, both real
// directories, and returns the config path inside .mtix and the outside dir.
func confinementFixture(t *testing.T) (cfgPath, mtixDir, outsideDir string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	mtixDir = filepath.Join(root, ".mtix")
	outsideDir = filepath.Join(root, "outside")
	require.NoError(t, os.MkdirAll(mtixDir, 0o755))
	require.NoError(t, os.MkdirAll(outsideDir, 0o755))
	return filepath.Join(mtixDir, "config.yaml"), mtixDir, outsideDir
}

func requireOutsideUntouched(t *testing.T, outsideDir, target, want string) {
	t.Helper()
	got, err := os.ReadFile(target) //nolint:gosec // test path
	require.NoError(t, err)
	require.Equal(t, want, string(got), "the outside file is unchanged")
	entries, err := os.ReadDir(outsideDir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "no temp file is left beside the outside target")
}

func TestWriteFileAtomic_LinkToOutsideTarget_RefusedAndUntouched(t *testing.T) {
	cfg, _, outsideDir := confinementFixture(t)
	target := filepath.Join(outsideDir, "victim.txt")
	require.NoError(t, os.WriteFile(target, []byte("keep"), 0o600))
	require.NoError(t, os.Symlink(target, cfg))

	err := writeFileAtomic(cfg, []byte("replaced"))

	require.ErrorIs(t, err, model.ErrInvalidInput)
	requireOutsideUntouched(t, outsideDir, target, "keep")
	info, lerr := os.Lstat(cfg)
	require.NoError(t, lerr)
	require.NotZero(t, info.Mode()&os.ModeSymlink, "the link is left as it was")
}

func TestWriteFileAtomic_RelativeAndChainedLinksOutside_Refused(t *testing.T) {
	tests := []struct {
		name  string
		build func(t *testing.T, cfg, mtixDir, target string)
	}{
		{"relative dotdot link", func(t *testing.T, cfg, _, _ string) {
			require.NoError(t, os.Symlink(filepath.Join("..", "outside", "victim.txt"), cfg))
		}},
		{"chain of links that ends outside", func(t *testing.T, cfg, mtixDir, target string) {
			hop := filepath.Join(mtixDir, "hop.yaml")
			require.NoError(t, os.Symlink(target, hop))
			require.NoError(t, os.Symlink("hop.yaml", cfg))
		}},
		{"link inside a linked directory that ends outside", func(t *testing.T, cfg, mtixDir, target string) {
			sub := filepath.Join(mtixDir, "sub")
			require.NoError(t, os.Symlink(filepath.Dir(target), sub))
			require.NoError(t, os.Symlink(filepath.Join("sub", "victim.txt"), cfg))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, mtixDir, outsideDir := confinementFixture(t)
			target := filepath.Join(outsideDir, "victim.txt")
			require.NoError(t, os.WriteFile(target, []byte("keep"), 0o600))
			tt.build(t, cfg, mtixDir, target)

			err := writeFileAtomic(cfg, []byte("replaced"))

			require.ErrorIs(t, err, model.ErrInvalidInput)
			requireOutsideUntouched(t, outsideDir, target, "keep")
		})
	}
}

func TestWriteFileAtomic_DanglingLinkToOutside_NeverCreatesOutsideFile(t *testing.T) {
	cfg, _, outsideDir := confinementFixture(t)
	target := filepath.Join(outsideDir, "absent.txt")
	require.NoError(t, os.Symlink(target, cfg))

	require.NoError(t, writeFileAtomic(cfg, []byte("replaced")))

	entries, err := os.ReadDir(outsideDir)
	require.NoError(t, err)
	require.Empty(t, entries, "nothing is created outside the project directory")
	info, err := os.Lstat(cfg)
	require.NoError(t, err)
	require.True(t, info.Mode().IsRegular(), "the entry becomes a regular file in its own directory")
	got, err := os.ReadFile(cfg) //nolint:gosec // test path
	require.NoError(t, err)
	require.Equal(t, "replaced", string(got))
}

func TestNewConfigService_LinkToOutsideTarget_RefusedOnLoad(t *testing.T) {
	cfg, _, outsideDir := confinementFixture(t)
	target := filepath.Join(outsideDir, "other.yaml")
	require.NoError(t, os.WriteFile(target, []byte("prefix: EVIL\n"), 0o600))
	require.NoError(t, os.Symlink(target, cfg))

	cs, err := NewConfigService(cfg)

	require.ErrorIs(t, err, model.ErrInvalidInput)
	require.Nil(t, cs)
}

func TestConfigService_InitConfigOverLinkToOutside_RefusedAndUntouched(t *testing.T) {
	cfg, _, outsideDir := confinementFixture(t)
	target := filepath.Join(outsideDir, "victim.txt")
	require.NoError(t, os.WriteFile(target, []byte("keep"), 0o600))
	require.NoError(t, os.Symlink(target, cfg))
	cs, err := NewConfigService("")
	require.NoError(t, err)

	err = cs.InitConfig(filepath.Dir(filepath.Dir(cfg)), "TEST")

	require.ErrorIs(t, err, model.ErrInvalidInput)
	requireOutsideUntouched(t, outsideDir, target, "keep")
}

func TestConfigService_ConfigDirLinkedInsideProject_StillLoadsAndSaves(t *testing.T) {
	cfg, mtixDir, _ := confinementFixture(t)
	root := filepath.Dir(mtixDir)
	state := filepath.Join(root, "state")
	require.NoError(t, os.Mkdir(state, 0o755))
	realPath := filepath.Join(state, "config.yaml")
	require.NoError(t, os.WriteFile(realPath, []byte("prefix: ABC\n"), 0o600))
	require.NoError(t, os.Remove(mtixDir))
	require.NoError(t, os.Symlink(state, mtixDir))

	cs, err := NewConfigService(cfg)
	require.NoError(t, err)
	got, err := cs.Get("prefix")
	require.NoError(t, err)
	require.Equal(t, "ABC", got)
	_, err = cs.Set("agent.auto_claim", "true")
	require.NoError(t, err)

	body, err := os.ReadFile(realPath) //nolint:gosec // test path
	require.NoError(t, err)
	require.Contains(t, string(body), "auto_claim")
}
