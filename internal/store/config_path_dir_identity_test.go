// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestResolveConfigPathIdentity_ExistingDir_ReturnsDirIdentity pins that the
// identity returned is the checked config directory's.
func TestResolveConfigPathIdentity_ExistingDir_ReturnsDirIdentity(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	dir := filepath.Join(root, ".mtix")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	cfg := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte("a: b\n"), 0o600))

	got, info, err := ResolveConfigPathIdentity(cfg)

	require.NoError(t, err)
	require.Equal(t, cfg, got)
	want, err := os.Stat(dir)
	require.NoError(t, err)
	require.True(t, os.SameFile(want, info), "the identity is the config directory's")
}

// TestResolveConfigPathIdentity_MissingDir_ReturnsNilIdentity pins that a
// missing directory gives the path unchanged and no identity.
func TestResolveConfigPathIdentity_MissingDir_ReturnsNilIdentity(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	cfg := filepath.Join(root, ".mtix", "config.yaml")

	got, info, err := ResolveConfigPathIdentity(cfg)

	require.NoError(t, err)
	require.Equal(t, cfg, got)
	require.Nil(t, info)
}
