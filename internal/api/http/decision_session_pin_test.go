// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package http

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecisionHeldDirectoryFailure(t *testing.T) {
	store := testSessionFiles(t)
	s := newDecisionServer(t, "127.0.0.1", nil)
	t.Cleanup(s.wsHub.Close)
	stop, err := s.PublishDecisionInstance(store)
	require.NoError(t, err)
	held := store.held
	require.True(t, held != nil)
	bad, err := os.Open(store.board)
	require.NoError(t, err)
	require.NoError(t, bad.Close())
	store.held = bad
	require.Error(t, store.Revoke())
	store.held = held
	require.Error(t, store.Revoke())
	require.NoError(t, stop())
	_, err = held.Stat()
	require.ErrorIs(t, err, os.ErrClosed)
	require.Error(t, store.Revoke())
}

func TestDecisionIdleServeReplacement(t *testing.T) {
	old := testSessionFiles(t)
	sessionServer(t, old)
	moved := filepath.Join(t.TempDir(), "original")
	require.NoError(t, os.Rename(old.board, moved))
	require.NoError(t, os.Mkdir(old.board, 0700))
	other, err := NewDecisionSessions(old.board)
	require.NoError(t, err)
	require.NoError(t, other.Revoke())
	require.Error(t, old.Revoke())
	require.NoError(t, os.Rename(old.board, filepath.Join(t.TempDir(), "replacement")))
	require.NoError(t, os.Rename(moved, old.board))
	require.Error(t, old.Revoke())
}

func TestDecisionPathFailureRetiresServe(t *testing.T) {
	store := testSessionFiles(t)
	sessionServer(t, store)
	moved := filepath.Join(t.TempDir(), "moved")
	require.NoError(t, os.Rename(store.board, moved))
	require.Error(t, store.Revoke())
	require.NoError(t, os.Rename(moved, store.board))
	require.Error(t, store.Revoke())
}

func TestDecisionStopPreservesOtherRegistration(t *testing.T) {
	first := testSessionFiles(t)
	second, err := NewDecisionSessions(first.board)
	require.NoError(t, err)
	s := newDecisionServer(t, "127.0.0.1", nil)
	t.Cleanup(s.wsHub.Close)
	stop, err := s.PublishDecisionInstance(first)
	require.NoError(t, err)
	peer, _ := sessionServer(t, second)
	require.NoError(t, stop())
	require.FileExists(t, filepath.Join(second.dir, peer.decisionInstance.record.name()))
	live, stale, err := second.Discover(t.Context())
	require.NoError(t, err)
	require.Empty(t, stale)
	require.Equal(t, 1, len(live))
	require.Equal(t, peer.config.Port, live[0].Port())
}
