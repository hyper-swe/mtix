// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package lifecycle_test

import (
	"os"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/keyring"
	"github.com/hyper-swe/mtix/internal/relay/lifecycle"
	"github.com/hyper-swe/mtix/internal/relay/metadata"
	"github.com/stretchr/testify/require"
)

// initRelay creates an authenticated relay and returns its record.
func initRelay(t *testing.T) (relayDir, keysDir string, doc *metadata.Relay) {
	t.Helper()
	relayDir, keysDir = dirs(t)
	_, err := lifecycle.Init(initReq(relayDir, keysDir))
	require.NoError(t, err)
	doc, err = metadata.Read(relayDir)
	require.NoError(t, err)
	return relayDir, keysDir, doc
}

// TestVerify_Modes covers the three handshake modes (MTIX-291.1, FR-21 5.6).
func TestVerify_Modes(t *testing.T) {
	_, keysDir, doc := initRelay(t)
	diverged := metadata.Project{Prefix: "MTIX", FirstEventHash: "ffff9999"}
	other := metadata.Project{Prefix: "OTHER", FirstEventHash: "aaaa1111"}

	tests := []struct {
		name    string
		mode    lifecycle.VerifyMode
		local   []metadata.Project
		wantErr error
	}{
		{"full matching anchor", lifecycle.VerifyFull, []metadata.Project{mtixProject()}, nil},
		{"full diverged anchor", lifecycle.VerifyFull, []metadata.Project{diverged}, lifecycle.ErrHistoryDiverged},
		{"full no shared project", lifecycle.VerifyFull, []metadata.Project{other}, lifecycle.ErrNoSharedProject},
		{"joiner ignores anchor", lifecycle.VerifyJoiner, []metadata.Project{diverged}, nil},
		{"joiner needs the prefix", lifecycle.VerifyJoiner, []metadata.Project{other}, lifecycle.ErrNoSharedProject},
		{"local checks no project", lifecycle.VerifyLocal, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := lifecycle.Verify(lifecycle.VerifyRequest{
				Doc: doc, KeysDir: keysDir, Local: tt.local, Authenticated: true, Mode: tt.mode,
			})
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, metadata.FirstKeyEpoch, res.KeyEpoch)
		})
	}
}

// TestVerify_ModeMismatchAndMissingKey covers the mode and key checks,
// which every mode runs.
func TestVerify_ModeMismatchAndMissingKey(t *testing.T) {
	_, keysDir, doc := initRelay(t)
	req := lifecycle.VerifyRequest{
		Doc: doc, KeysDir: keysDir, Local: []metadata.Project{mtixProject()},
		Authenticated: false, Mode: lifecycle.VerifyLocal,
	}
	_, err := lifecycle.Verify(req)
	require.ErrorIs(t, err, lifecycle.ErrModeMismatch)

	req.Authenticated = true
	// An empty key directory with the mode production requires (0700):
	// t.TempDir follows the process umask, and the perms check would
	// otherwise fire before the missing-key check under umask 022.
	req.KeysDir = t.TempDir()
	require.NoError(t, os.Chmod(req.KeysDir, 0o700))
	_, err = lifecycle.Verify(req)
	require.ErrorIs(t, err, keyring.ErrKeyAbsent)

	_, err = lifecycle.Verify(lifecycle.VerifyRequest{})
	require.ErrorIs(t, err, metadata.ErrRelayCorrupt)
}

// TestRotateKey_PriorNotPredecessor_RefusesBeforeAnyKey checks that a
// medium record that is not a successor of the stored copy stops rotate-key
// before a key is installed.
func TestRotateKey_PriorNotPredecessor_RefusesBeforeAnyKey(t *testing.T) {
	relayDir, keysDir, doc := initRelay(t)

	// A prior that already holds epoch 2 is ahead of the medium's epoch 1.
	ahead := *doc
	ahead.KeyEpochs = append([]metadata.KeyEpochBoundary(nil), doc.KeyEpochs...)
	require.NoError(t, ahead.AppendKeyEpoch(2, map[string]uint64{}))

	_, err := lifecycle.RotateKey(lifecycle.RotateRequest{
		RelayDir: relayDir, KeysDir: keysDir, Rand: nopRand{}, Prior: &ahead,
	})
	require.ErrorIs(t, err, metadata.ErrNotSuccessor)
	ring, err := keyring.Load(keysDir)
	require.NoError(t, err)
	_, forErr := ring.For(2)
	require.ErrorIs(t, forErr, keyring.ErrKeyAbsent, "no epoch 2 key installed on refusal")

	_, err = lifecycle.RotateKey(lifecycle.RotateRequest{
		RelayDir: relayDir, KeysDir: keysDir, Rand: nopRand{}, Prior: doc,
	})
	require.NoError(t, err, "an equal prior is a legal predecessor")
}

// TestRetirePeer_PriorRules covers the pre-check and the returned record.
func TestRetirePeer_PriorRules(t *testing.T) {
	relayDir, _, doc := initRelay(t)

	got, err := lifecycle.RetirePeer(relayDir, peerB, doc)
	require.NoError(t, err)
	require.Equal(t, []string{peerB}, got.RetiredPeers)

	again, err := lifecycle.RetirePeer(relayDir, peerB, doc)
	require.NoError(t, err)
	require.Equal(t, []string{peerB}, again.RetiredPeers, "no-op branch still returns the record")

	back, err := lifecycle.RejoinPeer(relayDir, peerB, doc)
	require.NoError(t, err)
	require.Empty(t, back.RetiredPeers)

	foreign := *doc
	foreign.RelayID = "01a0238b-d7d5-77cc-95c6-98a472ed9999"
	_, err = lifecycle.RetirePeer(relayDir, peerB, &foreign)
	require.ErrorIs(t, err, metadata.ErrNotSuccessor)
	_, err = lifecycle.RejoinPeer(relayDir, peerB, &foreign)
	require.ErrorIs(t, err, metadata.ErrNotSuccessor)
}

// TestRetirePeer_LegacyNoCopy_RecordsNothing checks that a nil prior skips
// the pre-check (a legacy peer has no copy to check against).
func TestRetirePeer_LegacyNoCopy_RecordsNothing(t *testing.T) {
	relayDir, _, _ := initRelay(t)
	got, err := lifecycle.RetirePeer(relayDir, peerB, nil)
	require.NoError(t, err)
	require.Equal(t, []string{peerB}, got.RetiredPeers)
}

// nopRand is a deterministic randomness source for key generation.
type nopRand struct{}

func (nopRand) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(i + 1)
	}
	return len(p), nil
}
