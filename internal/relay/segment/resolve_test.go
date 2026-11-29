// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package segment_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/stretchr/testify/require"
)

// TestResolveRoot_SymlinkedRoot_ReturnsRealPath is MTIX-321: the relay
// root may itself be a symlink, and is resolved once to its real path.
func TestResolveRoot_SymlinkedRoot_ReturnsRealPath(t *testing.T) {
	realDir := t.TempDir()
	wantReal, err := filepath.EvalSymlinks(realDir)
	require.NoError(t, err)
	link := filepath.Join(t.TempDir(), "relay-link")
	require.NoError(t, os.Symlink(realDir, link))
	chain := filepath.Join(t.TempDir(), "relay-chain")
	require.NoError(t, os.Symlink(link, chain))

	for _, root := range []string{realDir, link, chain} {
		got, err := segment.ResolveRoot(root)
		require.NoError(t, err)
		require.Equal(t, wantReal, got)
	}
}

// TestResolveRoot_MissingRoot_ReturnsItUnchanged keeps EnsureDir's
// create-a-missing-root behaviour: there is nothing to resolve yet.
func TestResolveRoot_MissingRoot_ReturnsItUnchanged(t *testing.T) {
	root := filepath.Join(t.TempDir(), "absent")
	got, err := segment.ResolveRoot(root)
	require.NoError(t, err)
	require.Equal(t, root, got)
}
