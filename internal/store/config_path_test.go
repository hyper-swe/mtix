// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store"
)

// layout is <tmp>/proj/.mtix (real), <tmp>/outside and <tmp> as the parent of
// the project root.
type layout struct{ tmp, proj, dir, outside string }

func newLayout(t *testing.T) layout {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	l := layout{tmp: tmp, proj: filepath.Join(tmp, "proj"), outside: filepath.Join(tmp, "outside")}
	l.dir = filepath.Join(l.proj, ".mtix")
	require.NoError(t, os.MkdirAll(l.dir, 0o755))
	require.NoError(t, os.MkdirAll(l.outside, 0o755))
	return l
}

func (l layout) cfg() string { return filepath.Join(l.dir, "config.yaml") }

// replaceDirWithLink removes the empty config directory and links it to target.
func (l layout) replaceDirWithLink(t *testing.T, target string) {
	t.Helper()
	require.NoError(t, os.Remove(l.dir))
	require.NoError(t, os.Symlink(target, l.dir))
}

func TestResolveConfigPath_Table(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, l layout)
		// want is the expected resolved path relative to the layout tmp dir,
		// or "" when the path is returned unchanged.
		want    string
		wantErr bool
	}{
		{"missing config directory passes through", func(t *testing.T, l layout) {
			require.NoError(t, os.Remove(l.dir))
		}, "", false},
		{"missing file passes through", func(*testing.T, layout) {}, "", false},
		{"dangling entry passes through", func(t *testing.T, l layout) {
			require.NoError(t, os.Symlink(filepath.Join(l.outside, "absent"), l.cfg()))
		}, "", false},
		{"regular file resolves to itself", func(t *testing.T, l layout) {
			require.NoError(t, os.WriteFile(l.cfg(), []byte("x"), 0o600))
		}, "proj/.mtix/config.yaml", false},
		{"entry link to a differently named file in the directory is refused", func(t *testing.T, l layout) {
			require.NoError(t, os.WriteFile(filepath.Join(l.dir, "real.yaml"), []byte("x"), 0o600))
			require.NoError(t, os.Symlink("real.yaml", l.cfg()))
		}, "", true},
		{"entry link to a sibling board export is refused", func(t *testing.T, l layout) {
			require.NoError(t, os.WriteFile(filepath.Join(l.dir, "tasks.json"), []byte("x"), 0o600))
			require.NoError(t, os.Symlink("tasks.json", l.cfg()))
		}, "", true},
		{"entry link to a sibling credential file is refused", func(t *testing.T, l layout) {
			require.NoError(t, os.WriteFile(filepath.Join(l.dir, "secrets"), []byte("x"), 0o600))
			require.NoError(t, os.Symlink("secrets", l.cfg()))
		}, "", true},
		{"entry link to a sibling with a similar name is refused", func(t *testing.T, l layout) {
			require.NoError(t, os.WriteFile(filepath.Join(l.dir, "config.yml"), []byte("x"), 0o600))
			require.NoError(t, os.Symlink("config.yml", l.cfg()))
		}, "", true},
		{"entry resolving outside is refused", func(t *testing.T, l layout) {
			f := filepath.Join(l.outside, "f")
			require.NoError(t, os.WriteFile(f, []byte("x"), 0o600))
			require.NoError(t, os.Symlink(f, l.cfg()))
		}, "", true},
		{"entry resolving to a directory is refused", func(t *testing.T, l layout) {
			require.NoError(t, os.Mkdir(filepath.Join(l.dir, "sub"), 0o755))
			require.NoError(t, os.Symlink("sub", l.cfg()))
		}, "", true},
		{"entry resolving to a file under a subdirectory is refused", func(t *testing.T, l layout) {
			require.NoError(t, os.MkdirAll(filepath.Join(l.dir, "data"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(l.dir, "data", "board.db"), []byte("x"), 0o600))
			require.NoError(t, os.Symlink(filepath.Join("data", "board.db"), l.cfg()))
		}, "", true},
		{"entry resolving to a file under the project root is refused", func(t *testing.T, l layout) {
			require.NoError(t, os.WriteFile(filepath.Join(l.proj, "other.yaml"), []byte("x"), 0o600))
			require.NoError(t, os.Symlink(filepath.Join("..", "other.yaml"), l.cfg()))
		}, "", true},
		{"entry link chain ending in a subdirectory is refused", func(t *testing.T, l layout) {
			require.NoError(t, os.MkdirAll(filepath.Join(l.dir, "data"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(l.dir, "data", "f"), []byte("x"), 0o600))
			require.NoError(t, os.Symlink(filepath.Join("data", "f"), filepath.Join(l.dir, "hop.yaml")))
			require.NoError(t, os.Symlink("hop.yaml", l.cfg()))
		}, "", true},
		{"looping entry is refused", func(t *testing.T, l layout) {
			require.NoError(t, os.Symlink("config.yaml", l.cfg()))
		}, "", true},
		{"config directory resolving outside the project is refused", func(t *testing.T, l layout) {
			l.replaceDirWithLink(t, l.outside)
		}, "", true},
		{"config directory resolving to the project parent is refused", func(t *testing.T, l layout) {
			l.replaceDirWithLink(t, l.tmp)
		}, "", true},
		{"config directory resolving to the project root is allowed", func(t *testing.T, l layout) {
			l.replaceDirWithLink(t, l.proj)
			require.NoError(t, os.WriteFile(filepath.Join(l.proj, "config.yaml"), []byte("x"), 0o600))
		}, "proj/config.yaml", false},
		{"config directory link inside the project is allowed", func(t *testing.T, l layout) {
			state := filepath.Join(l.proj, "state")
			require.NoError(t, os.Mkdir(state, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(state, "config.yaml"), []byte("x"), 0o600))
			l.replaceDirWithLink(t, state)
		}, "proj/state/config.yaml", false},
		{"looping config directory is refused", func(t *testing.T, l layout) {
			l.replaceDirWithLink(t, ".mtix")
		}, "", true},
		{"config directory linked into the repository metadata directory is refused", func(t *testing.T, l layout) {
			git := filepath.Join(l.proj, ".git")
			require.NoError(t, os.Mkdir(git, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(git, "config.yaml"), []byte("x"), 0o600))
			l.replaceDirWithLink(t, git)
		}, "", true},
		{"config directory linked below the repository metadata directory is refused", func(t *testing.T, l layout) {
			sub := filepath.Join(l.proj, ".git", "hooks")
			require.NoError(t, os.MkdirAll(sub, 0o755))
			l.replaceDirWithLink(t, sub)
		}, "", true},
		{"config directory linked to the project root with the entry linked to another root file is refused", func(t *testing.T, l layout) {
			require.NoError(t, os.WriteFile(filepath.Join(l.proj, "Makefile"), []byte("x"), 0o600))
			l.replaceDirWithLink(t, l.proj)
			require.NoError(t, os.Symlink("Makefile", filepath.Join(l.proj, "config.yaml")))
		}, "", true},
		{"config directory linked to the project root with the entry linked to the repository config is refused", func(t *testing.T, l layout) {
			require.NoError(t, os.MkdirAll(filepath.Join(l.proj, ".git"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(l.proj, ".git", "config"), []byte("x"), 0o600))
			l.replaceDirWithLink(t, l.proj)
			require.NoError(t, os.Symlink(filepath.Join(".git", "config"), filepath.Join(l.proj, "config.yaml")))
		}, "", true},
		{"config directory linked to a project directory named with two leading dots is allowed", func(t *testing.T, l layout) {
			dots := filepath.Join(l.proj, "..state")
			require.NoError(t, os.Mkdir(dots, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dots, "config.yaml"), []byte("x"), 0o600))
			l.replaceDirWithLink(t, dots)
		}, "proj/..state/config.yaml", false},
		{"config directory linked to a project directory whose name only starts like a metadata name is allowed", func(t *testing.T, l layout) {
			near := filepath.Join(l.proj, ".github")
			require.NoError(t, os.Mkdir(near, 0o755))
			require.NoError(t, os.MkdirAll(filepath.Join(l.proj, ".git"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(near, "config.yaml"), []byte("x"), 0o600))
			l.replaceDirWithLink(t, near)
		}, "proj/.github/config.yaml", false},
		{"name beginning with two dots as a plain file is allowed", func(t *testing.T, l layout) {
			require.NoError(t, os.WriteFile(filepath.Join(l.dir, "..data.yaml"), []byte("x"), 0o600))
			got, err := store.ResolveConfigPath(filepath.Join(l.dir, "..data.yaml"))
			require.NoError(t, err)
			require.Equal(t, filepath.Join(l.dir, "..data.yaml"), got)
		}, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := newLayout(t)
			tt.setup(t, l)

			got, err := store.ResolveConfigPath(l.cfg())

			if tt.wantErr {
				require.ErrorIs(t, err, model.ErrInvalidInput)
				require.Empty(t, got)
				return
			}
			require.NoError(t, err)
			if tt.want == "" {
				require.Equal(t, l.cfg(), got)
				return
			}
			require.Equal(t, filepath.Join(l.tmp, filepath.FromSlash(tt.want)), got)
		})
	}
}

// TestResolveConfigPath_DirLinkedToMetadataDirByOtherCase_Refused: the
// metadata directory is recognised by file identity, so a link spelled with a
// different case is refused where the filesystem folds case.
func TestResolveConfigPath_DirLinkedToMetadataDirByOtherCase_Refused(t *testing.T) {
	l := newLayout(t)
	git := filepath.Join(l.proj, ".git")
	require.NoError(t, os.Mkdir(git, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(git, "config.yaml"), []byte("x"), 0o600))
	other := filepath.Join(l.proj, ".GIT")
	if _, err := os.Stat(other); err != nil {
		t.Skip("the filesystem is case-sensitive: a differently cased name is a different directory")
	}
	l.replaceDirWithLink(t, other)

	got, err := store.ResolveConfigPath(l.cfg())

	require.ErrorIs(t, err, model.ErrInvalidInput)
	require.Empty(t, got)
}

func TestResolveConfigPath_RelativePath_IsMadeAbsolute(t *testing.T) {
	l := newLayout(t)
	require.NoError(t, os.WriteFile(l.cfg(), []byte("x"), 0o600))
	t.Chdir(l.proj)

	got, err := store.ResolveConfigPath(filepath.Join(".mtix", "config.yaml"))

	require.NoError(t, err)
	require.Equal(t, l.cfg(), got)
}
