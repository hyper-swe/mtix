// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package metadata_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/metadata"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/stretchr/testify/require"
)

// otherRelayID names a second relay, distinct from initConfig's.
const otherRelayID = "01a0238b-d7d5-77cc-95c6-98a472ed7804"

// TestResolve_MediumOutsideTheTableRows covers four Resolve outcomes of FR-21
// section 5.6 (MTIX-291.1 design section 4) that the row table leaves out: a
// different relay or a non-successor read off the bound path, an unreadable
// medium at the bound path, and a rotated medium checked without a key probe
// (MTIX-64.9.5.2).
func TestResolve_MediumOutsideTheTableRows(t *testing.T) {
	tests := []struct {
		name  string
		root  bool // the case relies on permission bits root ignores
		setup func(t *testing.T, r *resolveRig) metadata.ResolveRequest
		check func(t *testing.T, r *resolveRig, res *metadata.Resolution, err error)
	}{
		{
			name: "another relay off the bound path refuses without fallback",
			setup: func(t *testing.T, r *resolveRig) metadata.ResolveRequest {
				other := filepath.Join(filepath.Dir(r.relayDir), "other")
				require.NoError(t, os.MkdirAll(other, 0o700))
				cfg := initConfig()
				cfg.RelayID = otherRelayID
				doc, err := metadata.Init(cfg)
				require.NoError(t, err)
				require.NoError(t, metadata.Write(other, doc))
				req := r.req()
				req.RelayDir = other
				return req
			},
			check: func(t *testing.T, r *resolveRig, res *metadata.Resolution, err error) {
				require.ErrorIs(t, err, metadata.ErrBoundElsewhere)
				require.Equal(t, metadata.CodeMetaCorrupt, metadata.CodeOf(err))
				require.Contains(t, err.Error(), "the relay here is "+otherRelayID+", the copy is of "+r.doc.RelayID)
				require.Empty(t, res.Source, "no record is chosen off the bound path")
				require.Nil(t, res.Relay)
			},
		},
		{
			name: "same relay off the bound path that is no successor refuses without fallback",
			setup: func(t *testing.T, r *resolveRig) metadata.ResolveRequest {
				other := filepath.Join(filepath.Dir(r.relayDir), "moved")
				require.NoError(t, os.MkdirAll(other, 0o700))
				bad := baseDoc(t)
				bad.Projects[0].FirstEventHash = "ffff"
				require.NoError(t, metadata.Write(other, bad))
				req := r.req()
				req.RelayDir = other
				return req
			},
			check: func(t *testing.T, r *resolveRig, res *metadata.Resolution, err error) {
				require.ErrorIs(t, err, metadata.ErrBoundElsewhere)
				require.Equal(t, metadata.CodeMetaCorrupt, metadata.CodeOf(err))
				require.Contains(t, err.Error(), "this peer's copy is bound to "+r.relayDir)
				require.Contains(t, err.Error(), "not an extension of this peer's verified copy")
				require.Empty(t, res.Source, "no record is chosen off the bound path")
				require.False(t, res.Rebind)
			},
		},
		{
			name: "unreadable medium at the bound path falls back with the medium code",
			root: true,
			setup: func(t *testing.T, r *resolveRig) metadata.ResolveRequest {
				require.NoError(t, os.Chmod(r.medium(), 0o000))
				t.Cleanup(func() { _ = os.Chmod(r.medium(), 0o600) })
				return r.req()
			},
			check: func(t *testing.T, r *resolveRig, res *metadata.Resolution, err error) {
				require.NoError(t, err)
				require.Equal(t, metadata.SourceVerifiedCopy, res.Source)
				require.Equal(t, segment.CodeMediumUnreadable, res.Code)
				require.ErrorIs(t, res.MediumErr, segment.ErrMediumUnreadable)
				require.Equal(t, 1, r.sleeps, "one torn-read re-read before the fallback")
			},
		},
		{
			name: "rotated medium with no key probe is taken and refreshes the copy",
			setup: func(t *testing.T, r *resolveRig) metadata.ResolveRequest {
				require.NoError(t, metadata.Rewrite(r.relayDir, rotated(t, r.doc)))
				req := r.req()
				req.KeyPresent = nil
				return req
			},
			check: func(t *testing.T, _ *resolveRig, res *metadata.Resolution, err error) {
				require.NoError(t, err)
				require.Equal(t, metadata.SourceMedium, res.Source)
				require.Empty(t, res.Code)
				require.True(t, res.Refresh)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.root && os.Geteuid() == 0 {
				t.Skip("permission bits do not constrain root")
			}
			r := newResolveRig(t)
			res, err := metadata.Resolve(tt.setup(t, r))
			tt.check(t, r, res, err)
		})
	}
}
