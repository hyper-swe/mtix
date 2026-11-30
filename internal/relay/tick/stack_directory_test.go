// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package tick_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/relay/tick"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOpen_SymlinkedDirectory_RefusesBeforeCreatingSegments verifies the
// path refusal in FR-21 §5.1 and §11.5 (MTIX-64.9.5).
func TestOpen_SymlinkedDirectory_RefusesBeforeCreatingSegments(t *testing.T) {
	for _, parts := range [][]string{
		{tick.PeersDirName},
		{tick.PeersDirName, peerA},
		{tick.PeersDirName, peerA, tick.SegmentsDirName},
	} {
		relative := filepath.Join(parts...)
		t.Run(relative, func(t *testing.T) {
			r := newRelay(t, false)
			cfg := r.config()
			outside := t.TempDir()
			link := filepath.Join(cfg.RelayDir, relative)
			require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o700))
			require.NoError(t, os.Symlink(outside, link))

			stack, err := tick.Open(cfg)
			assert.ErrorIs(t, err, segment.ErrSymlink)
			assert.Nil(t, stack)
			entries, err := os.ReadDir(outside)
			require.NoError(t, err)
			assert.Empty(t, entries, "opening the stack must leave the symlink destination untouched")
		})
	}
}

// TestOpen_MissingDirectories_AreCreated verifies that ordinary missing
// directories are still created and Open succeeds (MTIX-305).
func TestOpen_MissingDirectories_AreCreated(t *testing.T) {
	r := newRelay(t, false)
	cfg := r.config()
	stack, err := tick.Open(cfg)
	require.NoError(t, err)
	require.NotNil(t, stack)
	fi, err := os.Lstat(filepath.Join(cfg.RelayDir, tick.PeersDirName, peerA, tick.SegmentsDirName))
	require.NoError(t, err)
	assert.True(t, fi.IsDir())
}

// TestOpen_MissingRelayRoot_RefusesWithoutCreatingIt verifies that Open
// never invents a relay: with no relay root there is no relay.json, so it
// fails on the metadata read and creates nothing (MTIX-305).
func TestOpen_MissingRelayRoot_RefusesWithoutCreatingIt(t *testing.T) {
	r := newRelay(t, false)
	cfg := r.config()
	cfg.RelayDir = filepath.Join(t.TempDir(), "absent", "relay")

	stack, err := tick.Open(cfg)
	require.Error(t, err)
	assert.Nil(t, stack)
	_, statErr := os.Lstat(cfg.RelayDir)
	assert.True(t, os.IsNotExist(statErr), "Open must not create the relay root")
}

// TestOpen_SymlinkedRelayRoot_ResolvesOnceAndWorksUnderRealPath is
// MTIX-321: the relay root itself may be a symlink. Open resolves it once;
// the stack publishes and ingests under the real path even if the link is
// retargeted afterwards, and RELAY_SYMLINK still applies below the root.
func TestOpen_SymlinkedRelayRoot_ResolvesOnceAndWorksUnderRealPath(t *testing.T) {
	r := newRelay(t, false)
	r.journal(t, 1)
	realDir, err := filepath.EvalSymlinks(r.relayDir)
	require.NoError(t, err)
	link := filepath.Join(t.TempDir(), "relay-link")
	require.NoError(t, os.Symlink(r.relayDir, link))
	cfg := r.config()
	cfg.RelayDir = link

	stack, err := tick.Open(cfg)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(realDir, tick.PeersDirName), stack.PeersDir)

	elsewhere := t.TempDir()
	require.NoError(t, os.Remove(link))
	require.NoError(t, os.Symlink(elsewhere, link))
	res, err := stack.Pass(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, res.Published)
	_, err = os.Stat(filepath.Join(realDir, tick.PeersDirName, peerA, tick.SegmentsDirName, segment.FileName(1)))
	require.NoError(t, err, "the segment lands under the resolved real root")
	entries, err := os.ReadDir(elsewhere)
	require.NoError(t, err)
	assert.Empty(t, entries, "a link retargeted after Open must not receive writes")
}

// TestOpen_SymlinkBelowSymlinkedRoot_StillRefused keeps MTIX-305 for
// peers/ under a root that is itself a link.
func TestOpen_SymlinkBelowSymlinkedRoot_StillRefused(t *testing.T) {
	r := newRelay(t, false)
	link := filepath.Join(t.TempDir(), "relay-link")
	require.NoError(t, os.Symlink(r.relayDir, link))
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(r.relayDir, tick.PeersDirName)))
	cfg := r.config()
	cfg.RelayDir = link

	stack, err := tick.Open(cfg)
	assert.ErrorIs(t, err, segment.ErrSymlink)
	assert.Nil(t, stack)
	entries, err := os.ReadDir(outside)
	require.NoError(t, err)
	assert.Empty(t, entries)
}
