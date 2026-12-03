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

// TestResolveConfigPath_DirIsMetadataDirUnderOtherName_Refused pins that the
// metadata-directory check compares file identity, not spelling, on any
// filesystem: here the metadata entry is a link to a directory with another
// name, and the config directory is a link to that same directory.
func TestResolveConfigPath_DirIsMetadataDirUnderOtherName_Refused(t *testing.T) {
	l := newLayout(t)
	target := filepath.Join(l.proj, "vcs-data")
	require.NoError(t, os.Mkdir(target, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(target, "config.yaml"), []byte("x"), 0o600))
	require.NoError(t, os.Symlink(target, filepath.Join(l.proj, ".git")))
	l.replaceDirWithLink(t, target)

	got, err := store.ResolveConfigPath(l.cfg())

	require.ErrorIs(t, err, model.ErrInvalidInput)
	require.Empty(t, got)
}

// TestResolveConfigPath_DirNamedLikeMetadataButDistinct_Allowed is the
// counterpart: a directory that is not the metadata directory is accepted even
// when the metadata entry exists, so the check cannot pass by refusing all.
func TestResolveConfigPath_DirNamedLikeMetadataButDistinct_Allowed(t *testing.T) {
	l := newLayout(t)
	require.NoError(t, os.Mkdir(filepath.Join(l.proj, ".git"), 0o755))
	require.NoError(t, os.WriteFile(l.cfg(), []byte("x"), 0o600))

	got, err := store.ResolveConfigPath(l.cfg())

	require.NoError(t, err)
	require.Equal(t, l.cfg(), got)
}

// TestResolveConfigPath_MetadataEntryUnreadable_Refused pins that a metadata
// entry that cannot be inspected is refused, never treated as absent.
func TestResolveConfigPath_MetadataEntryUnreadable_Refused(t *testing.T) {
	l := newLayout(t)
	require.NoError(t, os.WriteFile(l.cfg(), []byte("x"), 0o600))
	require.NoError(t, os.Symlink(".git", filepath.Join(l.proj, ".git")))

	got, err := store.ResolveConfigPath(l.cfg())

	require.ErrorIs(t, err, model.ErrInvalidInput)
	require.Empty(t, got)
}
