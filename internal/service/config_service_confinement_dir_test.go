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

// redirectedDirFixture builds <tmp>/proj with .mtix a link to <tmp>/other,
// which holds a config.yaml. It returns the config path, the project root and
// the other directory.
func redirectedDirFixture(t *testing.T) (cfg, proj, other string) {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	proj = filepath.Join(tmp, "proj")
	other = filepath.Join(tmp, "other")
	require.NoError(t, os.MkdirAll(proj, 0o755))
	require.NoError(t, os.MkdirAll(other, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(other, "config.yaml"), []byte("keep"), 0o600))
	require.NoError(t, os.Symlink(other, filepath.Join(proj, ".mtix")))
	return filepath.Join(proj, ".mtix", "config.yaml"), proj, other
}

func requireOtherUntouched(t *testing.T, other string) {
	t.Helper()
	entries, err := os.ReadDir(other)
	require.NoError(t, err)
	require.Len(t, entries, 1, "nothing is added beside the other directory's file")
	got, err := os.ReadFile(filepath.Join(other, "config.yaml")) //nolint:gosec // test path
	require.NoError(t, err)
	require.Equal(t, "keep", string(got))
}

func TestConfigService_RedirectedConfigDir_RefusedOnSaveLoadAndInit(t *testing.T) {
	cfg, proj, other := redirectedDirFixture(t)

	require.ErrorIs(t, writeFileAtomic(cfg, []byte("replaced")), model.ErrInvalidInput)
	_, err := NewConfigService(cfg)
	require.ErrorIs(t, err, model.ErrInvalidInput)
	empty, err := NewConfigService("")
	require.NoError(t, err)
	require.ErrorIs(t, empty.InitConfig(proj, "TEST"), model.ErrInvalidInput)

	requireOtherUntouched(t, other)
}

func TestConfigService_RedirectedConfigDirWithoutFile_NothingCreatedThere(t *testing.T) {
	cfg, _, other := redirectedDirFixture(t)
	require.NoError(t, os.Remove(filepath.Join(other, "config.yaml")))

	require.ErrorIs(t, writeFileAtomic(cfg, []byte("x")), model.ErrInvalidInput)

	entries, err := os.ReadDir(other)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestConfigService_ConfigDirLinkInsideProject_StillWorks(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	proj := filepath.Join(tmp, "proj")
	state := filepath.Join(proj, "state")
	require.NoError(t, os.MkdirAll(state, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(state, "config.yaml"), []byte("prefix: ABC\n"), 0o600))
	require.NoError(t, os.Symlink(state, filepath.Join(proj, ".mtix")))
	cfg := filepath.Join(proj, ".mtix", "config.yaml")

	cs, err := NewConfigService(cfg)
	require.NoError(t, err)
	_, err = cs.Set("agent.auto_claim", "true")
	require.NoError(t, err)

	body, err := os.ReadFile(filepath.Join(state, "config.yaml")) //nolint:gosec // test path
	require.NoError(t, err)
	require.Contains(t, string(body), "auto_claim")
}

func TestWriteFileAtomic_PathBoundaryCases(t *testing.T) {
	tests := []struct {
		name    string
		build   func(t *testing.T, cfg, mtixDir, outsideDir string)
		wantErr bool
	}{
		{"entry resolving to the parent directory", func(t *testing.T, cfg, mtixDir, _ string) {
			require.NoError(t, os.Symlink(filepath.Dir(mtixDir), cfg))
		}, true},
		{"entry resolving to its own directory", func(t *testing.T, cfg, mtixDir, _ string) {
			require.NoError(t, os.Symlink(mtixDir, cfg))
		}, true},
		{"entry resolving to a directory inside", func(t *testing.T, cfg, mtixDir, _ string) {
			require.NoError(t, os.Mkdir(filepath.Join(mtixDir, "sub"), 0o755))
			require.NoError(t, os.Symlink("sub", cfg))
		}, true},
		{"config directory named with two leading dots inside the project", func(t *testing.T, cfg, mtixDir, _ string) {
			dots := filepath.Join(filepath.Dir(mtixDir), "..state")
			require.NoError(t, os.Mkdir(dots, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dots, "config.yaml"), []byte("old"), 0o600))
			require.NoError(t, os.Remove(mtixDir))
			require.NoError(t, os.Symlink("..state", mtixDir))
		}, false},
		{"resolution loop", func(t *testing.T, cfg, mtixDir, _ string) {
			require.NoError(t, os.Symlink("b.yaml", filepath.Join(mtixDir, "a.yaml")))
			require.NoError(t, os.Symlink("a.yaml", filepath.Join(mtixDir, "b.yaml")))
			require.NoError(t, os.Symlink("a.yaml", cfg))
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, mtixDir, outsideDir := confinementFixture(t)
			tt.build(t, cfg, mtixDir, outsideDir)
			root := filepath.Dir(mtixDir)
			before, err := os.ReadDir(root)
			require.NoError(t, err)

			err = writeFileAtomic(cfg, []byte("replaced"))
			_, loadErr := NewConfigService(cfg)

			after, rerr := os.ReadDir(root)
			require.NoError(t, rerr)
			require.Equal(t, len(before), len(after), "no temp file is left in the project root")
			if tt.wantErr {
				require.ErrorIs(t, err, model.ErrInvalidInput)
				if tt.name != "entry resolving to a directory inside" {
					require.ErrorIs(t, loadErr, model.ErrInvalidInput)
				}
				return
			}
			require.NoError(t, err)
			got, readErr := os.ReadFile(filepath.Join(root, "..state", "config.yaml")) //nolint:gosec // test path
			require.NoError(t, readErr)
			require.Equal(t, "replaced", string(got), "the write lands in the linked directory")
		})
	}
}

func TestWriteFileAtomic_RelativeConfigPathWithAbsoluteOutsideTarget_Refused(t *testing.T) {
	cfg, mtixDir, outsideDir := confinementFixture(t)
	target := filepath.Join(outsideDir, "victim.txt")
	require.NoError(t, os.WriteFile(target, []byte("keep"), 0o600))
	require.NoError(t, os.Symlink(target, cfg))
	t.Chdir(filepath.Dir(mtixDir))

	err := writeFileAtomic(filepath.Join(".mtix", "config.yaml"), []byte("replaced"))

	require.ErrorIs(t, err, model.ErrInvalidInput)
	requireOutsideUntouched(t, outsideDir, target, "keep")
}

func TestConfigService_ConfigDirResolvingToProjectParent_RefusedOnSaveLoadAndInit(t *testing.T) {
	cfg, proj, _ := redirectedDirFixture(t)
	parent := filepath.Dir(proj)
	require.NoError(t, os.Remove(filepath.Join(proj, ".mtix")))
	require.NoError(t, os.Symlink(parent, filepath.Join(proj, ".mtix")))
	parentFile := filepath.Join(parent, "config.yaml")
	require.NoError(t, os.WriteFile(parentFile, []byte("keep"), 0o600))
	before, err := os.ReadDir(parent)
	require.NoError(t, err)

	require.ErrorIs(t, writeFileAtomic(cfg, []byte("replaced")), model.ErrInvalidInput)
	_, err = NewConfigService(cfg)
	require.ErrorIs(t, err, model.ErrInvalidInput)
	empty, err := NewConfigService("")
	require.NoError(t, err)
	require.ErrorIs(t, empty.InitConfig(proj, "TEST"), model.ErrInvalidInput)

	got, err := os.ReadFile(parentFile) //nolint:gosec // test path
	require.NoError(t, err)
	require.Equal(t, "keep", string(got))
	after, err := os.ReadDir(parent)
	require.NoError(t, err)
	require.Equal(t, len(before), len(after), "nothing is created above the project")
}
