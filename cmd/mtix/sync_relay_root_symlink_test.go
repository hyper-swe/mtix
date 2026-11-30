// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/tick"
	"github.com/stretchr/testify/require"
)

// symlinkedRelayRoot points sync.relay.dir at a symlink to the diagnostic
// relay and returns the link and the resolved real path (MTIX-321).
func symlinkedRelayRoot(t *testing.T) (link, realDir string) {
	t.Helper()
	dir, _ := initDiagnosticRelay(t, true)
	// The fixture stays a relay-only peer; a test that must create a root does
	// it through runCreateAsHybridPeer, which sets a hub DSN for that call only.
	realDir, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	link = filepath.Join(t.TempDir(), "relay-link")
	require.NoError(t, os.Symlink(dir, link))
	setDiagnosticConfig(t, "sync.relay.dir", link)
	return link, realDir
}

func TestAppendRelayChecks_SymlinkedRoot_PassesWithInfoRowNamingRealPath(t *testing.T) {
	link, realDir := symlinkedRelayRoot(t)
	require.NoError(t, runCreateAsHybridPeer(t, "Publishable task"))

	got := appendRelayChecks(t.Context(), DoctorReport{OverallPass: true})
	require.True(t, got.OverallPass, "a symlinked relay root is not a failure")
	require.Equal(t, DoctorCheck{Name: "relay reachable", Pass: true, Detail: realDir}, got.Checks[0])
	info := got.Checks[1]
	require.Equal(t, "relay root", info.Name)
	require.True(t, info.Pass)
	require.False(t, info.Warn)
	require.Contains(t, info.Detail, "INFO")
	require.Contains(t, info.Detail, link)
	require.Contains(t, info.Detail, realDir)
	require.NotContains(t, info.Detail, "RELAY_SYMLINK")
	require.Equal(t, "relay record", got.Checks[2].Name)

	raw, err := json.Marshal(got)
	require.NoError(t, err)
	require.Contains(t, string(raw), "relay root")
	require.Contains(t, string(raw), realDir)
}

func TestAppendRelayChecks_SymlinkBelowSymlinkedRoot_StillRelaySymlink(t *testing.T) {
	_, realDir := symlinkedRelayRoot(t)
	peers := filepath.Join(realDir, tick.PeersDirName)
	require.NoError(t, os.Remove(peers))
	require.NoError(t, os.Symlink(t.TempDir(), peers))

	got := appendRelayChecks(t.Context(), DoctorReport{OverallPass: true})
	require.False(t, got.OverallPass)
	last := got.Checks[len(got.Checks)-1]
	require.False(t, last.Pass)
	require.Contains(t, last.Detail, "RELAY_SYMLINK")
}

func TestRequireRelay_SymlinkedRoot_ReturnsResolvedRealPath(t *testing.T) {
	_, realDir := symlinkedRelayRoot(t)
	got, err := requireRelay()
	require.NoError(t, err)
	require.Equal(t, realDir, got)
}

func TestCollectRelayStatus_SymlinkedRoot_ReportsRealPath(t *testing.T) {
	_, realDir := symlinkedRelayRoot(t)
	rep, err := collectRelayStatus(t.Context())
	require.NoError(t, err)
	require.Equal(t, realDir, rep.Dir)
}

func TestOpenRelayStack_SymlinkedRoot_TickWorksUnderRealPath(t *testing.T) {
	_, realDir := symlinkedRelayRoot(t)
	require.NoError(t, runCreateAsHybridPeer(t, "Publishable task"))
	stack, err := openRelayStack()
	require.NoError(t, err)
	require.Equal(t, filepath.Join(realDir, tick.PeersDirName), stack.PeersDir)
	res, err := stack.Pass(t.Context())
	require.NoError(t, err)
	require.Positive(t, res.Published)
}
