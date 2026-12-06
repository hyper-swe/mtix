// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package metadata_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/relay/metadata"
	"github.com/stretchr/testify/require"
)

// resolveRig is a relay root with a recorded copy bound to it.
type resolveRig struct {
	relayDir string
	local    string
	doc      *metadata.Relay
	sleeps   int
}

func newResolveRig(t *testing.T) *resolveRig {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	rig := &resolveRig{relayDir: filepath.Join(root, "relay"), local: filepath.Join(root, "local")}
	require.NoError(t, os.MkdirAll(rig.relayDir, 0o700))
	rig.doc = baseDoc(t)
	require.NoError(t, metadata.Write(rig.relayDir, rig.doc))
	require.NoError(t, metadata.SaveVerified(rig.local, rig.doc,
		metadata.Binding{RelayDir: rig.relayDir, SavedBy: "attach"}, metadata.SaveCreate))
	return rig
}

func (r *resolveRig) req() metadata.ResolveRequest {
	return metadata.ResolveRequest{
		RelayDir: r.relayDir, LocalDir: r.local, PeerID: peerA,
		KeyPresent: func(uint16) bool { return true },
		Sleep:      func(time.Duration) { r.sleeps++ },
	}
}

func (r *resolveRig) medium() string { return filepath.Join(r.relayDir, metadata.FileName) }

func (r *resolveRig) mountOwnSegments(t *testing.T) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(r.relayDir, "peers", peerA, "segments"), 0o700))
}

// TestResolve_TableOfRows covers the design section 4 table.
func TestResolve_TableOfRows(t *testing.T) {
	t.Run("row 1: healthy and equal uses the medium", func(t *testing.T) {
		r := newResolveRig(t)
		res, err := metadata.Resolve(r.req())
		require.NoError(t, err)
		require.Equal(t, metadata.SourceMedium, res.Source)
		require.False(t, res.Refresh)
	})
	t.Run("row 1: a legal successor asks for a refresh", func(t *testing.T) {
		r := newResolveRig(t)
		require.NoError(t, metadata.Rewrite(r.relayDir, rotated(t, r.doc)))
		res, err := metadata.Resolve(r.req())
		require.NoError(t, err)
		require.True(t, res.Refresh)
	})
	t.Run("row 2: a new epoch whose key is absent runs from the copy", func(t *testing.T) {
		r := newResolveRig(t)
		require.NoError(t, metadata.Rewrite(r.relayDir, rotated(t, r.doc)))
		req := r.req()
		req.KeyPresent = func(uint16) bool { return false }
		res, err := metadata.Resolve(req)
		require.NoError(t, err)
		require.Equal(t, metadata.SourceVerifiedCopy, res.Source)
		require.Equal(t, metadata.CodeKeyAbsent, res.Code)
		require.False(t, res.Refresh)
	})
	t.Run("row 3: not a legal successor falls back", func(t *testing.T) {
		r := newResolveRig(t)
		bad := baseDoc(t)
		bad.Projects[0].FirstEventHash = "ffff"
		require.NoError(t, os.Remove(r.medium()))
		require.NoError(t, metadata.Write(r.relayDir, bad))
		res, err := metadata.Resolve(r.req())
		require.NoError(t, err)
		require.Equal(t, metadata.SourceVerifiedCopy, res.Source)
		require.Equal(t, metadata.CodeMetaCorrupt, res.Code)
		require.ErrorIs(t, res.MediumErr, metadata.ErrNotSuccessor)
	})
	t.Run("row 4: another relay id at the bound dir falls back naming both", func(t *testing.T) {
		r := newResolveRig(t)
		other := baseDoc(t)
		other.RelayID = "01a0238b-d7d5-77cc-95c6-98a472ed9999"
		require.NoError(t, os.Remove(r.medium()))
		require.NoError(t, metadata.Write(r.relayDir, other))
		res, err := metadata.Resolve(r.req())
		require.NoError(t, err)
		require.Equal(t, metadata.CodeMetaCorrupt, res.Code)
		require.ErrorContains(t, res.MediumErr, other.RelayID)
		require.ErrorContains(t, res.MediumErr, r.doc.RelayID)
	})
	t.Run("row 5: another relay id at another dir is refused", func(t *testing.T) {
		r := newResolveRig(t)
		moved := filepath.Join(t.TempDir(), "moved")
		require.NoError(t, os.MkdirAll(moved, 0o700))
		other := baseDoc(t)
		other.RelayID = "01a0238b-d7d5-77cc-95c6-98a472ed9999"
		require.NoError(t, metadata.Write(moved, other))
		req := r.req()
		req.RelayDir = moved
		_, err := metadata.Resolve(req)
		require.ErrorIs(t, err, metadata.ErrBoundElsewhere)
		require.ErrorIs(t, err, metadata.ErrRelayCorrupt)
	})
	t.Run("row 6: the same relay at another dir uses the medium and asks to rebind", func(t *testing.T) {
		r := newResolveRig(t)
		moved := filepath.Join(t.TempDir(), "moved")
		require.NoError(t, os.MkdirAll(moved, 0o700))
		require.NoError(t, metadata.Write(moved, r.doc))
		req := r.req()
		req.RelayDir = moved
		res, err := metadata.Resolve(req)
		require.NoError(t, err)
		require.True(t, res.Rebind)
		require.Equal(t, metadata.SourceMedium, res.Source)
	})
	t.Run("row 7: a refused medium at another dir is refused, no fallback", func(t *testing.T) {
		r := newResolveRig(t)
		moved := filepath.Join(t.TempDir(), "moved")
		require.NoError(t, os.MkdirAll(moved, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(moved, metadata.FileName), []byte("{bad"), 0o600))
		req := r.req()
		req.RelayDir = moved
		_, err := metadata.Resolve(req)
		require.ErrorIs(t, err, metadata.ErrBoundElsewhere)
	})
	t.Run("row 8: corrupt falls back", func(t *testing.T) {
		r := newResolveRig(t)
		require.NoError(t, os.WriteFile(r.medium(), []byte("{bad"), 0o600))
		res, err := metadata.Resolve(r.req())
		require.NoError(t, err)
		require.Equal(t, metadata.SourceVerifiedCopy, res.Source)
		require.Equal(t, metadata.CodeMetaCorrupt, res.Code)
	})
	t.Run("row 9: a symlink falls back and is never followed", func(t *testing.T) {
		r := newResolveRig(t)
		require.NoError(t, os.Remove(r.medium()))
		require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), r.medium()))
		res, err := metadata.Resolve(r.req())
		require.NoError(t, err)
		require.Equal(t, metadata.CodeMetaSymlink, res.Code)
		require.Zero(t, r.sleeps, "a symlink is not a torn read")
	})
	t.Run("row 10: absent on a mounted relay falls back", func(t *testing.T) {
		r := newResolveRig(t)
		r.mountOwnSegments(t)
		require.NoError(t, os.Remove(r.medium()))
		res, err := metadata.Resolve(r.req())
		require.NoError(t, err)
		require.Equal(t, metadata.CodeMetaAbsent, res.Code)
	})
	t.Run("row 10: absent on an unmounted-looking root is refused", func(t *testing.T) {
		r := newResolveRig(t)
		require.NoError(t, os.Remove(r.medium()))
		_, err := metadata.Resolve(r.req())
		require.ErrorIs(t, err, metadata.ErrRelayAbsent)
	})
	t.Run("row 10: a symlinked segments dir does not count as mounted", func(t *testing.T) {
		r := newResolveRig(t)
		require.NoError(t, os.MkdirAll(filepath.Join(r.relayDir, "peers", peerA), 0o700))
		require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(r.relayDir, "peers", peerA, "segments")))
		require.NoError(t, os.Remove(r.medium()))
		_, err := metadata.Resolve(r.req())
		require.ErrorIs(t, err, metadata.ErrRelayAbsent)
	})
	t.Run("row 11: no copy uses a healthy medium", func(t *testing.T) {
		r := newResolveRig(t)
		req := r.req()
		req.LocalDir = filepath.Join(t.TempDir(), "none")
		res, err := metadata.Resolve(req)
		require.NoError(t, err)
		require.Equal(t, metadata.SourceMedium, res.Source)
		require.ErrorIs(t, res.CopyErr, metadata.ErrVerifiedAbsent)
	})
	t.Run("row 12: no copy and a refused medium is refused as before", func(t *testing.T) {
		r := newResolveRig(t)
		require.NoError(t, os.WriteFile(r.medium(), []byte("{bad"), 0o600))
		req := r.req()
		req.LocalDir = filepath.Join(t.TempDir(), "none")
		_, err := metadata.Resolve(req)
		require.ErrorIs(t, err, metadata.ErrRelayCorrupt)
	})
}

// TestResolve_TornFirstRead_SecondReadValid_UsesMedium covers N12: one re-read
// absorbs a torn non-atomic write; the sleep is injected.
func TestResolve_TornFirstRead_SecondReadValid_UsesMedium(t *testing.T) {
	r := newResolveRig(t)
	require.NoError(t, os.WriteFile(r.medium(), []byte("{bad"), 0o600))
	req := r.req()
	req.Sleep = func(time.Duration) {
		r.sleeps++
		require.NoError(t, os.Remove(r.medium()))
		require.NoError(t, metadata.Write(r.relayDir, r.doc))
	}
	res, err := metadata.Resolve(req)
	require.NoError(t, err)
	require.Equal(t, metadata.SourceMedium, res.Source)
	require.Equal(t, 1, r.sleeps)
}

func TestResolve_TornFirstRead_BothReadsRefused_FallsBack(t *testing.T) {
	r := newResolveRig(t)
	require.NoError(t, os.WriteFile(r.medium(), []byte("{bad"), 0o600))
	res, err := metadata.Resolve(r.req())
	require.NoError(t, err)
	require.Equal(t, metadata.SourceVerifiedCopy, res.Source)
	require.Equal(t, 1, r.sleeps, "exactly one re-read")
}
