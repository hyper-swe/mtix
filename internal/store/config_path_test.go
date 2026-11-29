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
		{"entry link inside the directory resolves to its target", func(t *testing.T, l layout) {
			require.NoError(t, os.WriteFile(filepath.Join(l.dir, "real.yaml"), []byte("x"), 0o600))
			require.NoError(t, os.Symlink("real.yaml", l.cfg()))
		}, "proj/.mtix/real.yaml", false},
		{"entry resolving outside is refused", func(t *testing.T, l layout) {
			f := filepath.Join(l.outside, "f")
			require.NoError(t, os.WriteFile(f, []byte("x"), 0o600))
			require.NoError(t, os.Symlink(f, l.cfg()))
		}, "", true},
		{"entry resolving to a directory is refused", func(t *testing.T, l layout) {
			require.NoError(t, os.Mkdir(filepath.Join(l.dir, "sub"), 0o755))
			require.NoError(t, os.Symlink("sub", l.cfg()))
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
		{"name beginning with two dots inside the directory is allowed", func(t *testing.T, l layout) {
			require.NoError(t, os.WriteFile(filepath.Join(l.dir, "..data.yaml"), []byte("x"), 0o600))
			require.NoError(t, os.Symlink("..data.yaml", l.cfg()))
		}, "proj/.mtix/..data.yaml", false},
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

func TestResolveConfigPath_RelativePath_IsMadeAbsolute(t *testing.T) {
	l := newLayout(t)
	require.NoError(t, os.WriteFile(l.cfg(), []byte("x"), 0o600))
	t.Chdir(l.proj)

	got, err := store.ResolveConfigPath(filepath.Join(".mtix", "config.yaml"))

	require.NoError(t, err)
	require.Equal(t, l.cfg(), got)
}
