// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package ingest_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/relay/ingest"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/stretchr/testify/require"
)

func TestDecisionBaseline_RelayDrain_SetsBaseline(t *testing.T) {
	for _, initialFiles := range []bool{false, true} {
		r := newPeerRig(t)
		in, err := ingest.New(r.config())
		require.NoError(t, err)
		db, err := sql.Open("sqlite", r.dbPath)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, db.Close()) })
		var at sql.NullString
		if initialFiles {
			ev := event(t, model.OpCreateNode, "PROJ-1", 1, &model.CreateNodePayload{Title: "task"})
			r.publish(t, fleetKey, marshalEvents(t, ev)...)
			stats, err := in.IngestAll(t.Context())
			require.NoError(t, err)
			require.Equal(t, 1, stats.Applied)
			// A poll that delivered records has yet to observe an empty drain.
			require.NoError(t, db.QueryRow("SELECT baseline_at FROM decision_local_meta WHERE id=1").Scan(&at))
			require.False(t, at.Valid)
		}
		var first string
		for i := 0; i < 2; i++ {
			_, err := in.IngestAll(t.Context())
			require.NoError(t, err)
			// The first completed empty poll is enough, even on an empty board.
			require.NoError(t, db.QueryRow("SELECT baseline_at FROM decision_local_meta WHERE id=1").Scan(&at))
			require.True(t, at.Valid)
			if i == 0 {
				first = at.String
			} else {
				require.Equal(t, first, at.String)
			}
		}
	}
}

func (f *fakeStore) CompleteDecisionCatchUp(ctx context.Context, relay bool) error {
	return f.inner.CompleteDecisionCatchUp(ctx, relay)
}

func TestDecisionBaseline_RelayPartialTail_LeavesBaselineUnset(t *testing.T) {
	r := newPeerRig(t)
	ev := event(t, model.OpCreateNode, "PROJ-1", 1, &model.CreateNodePayload{Title: "partial"})
	r.publish(t, fleetKey, marshalEvents(t, ev)...)
	path := filepath.Join(r.segDir, segment.FileName(1))
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.NoError(t, os.Truncate(path, info.Size()-1))
	in, err := ingest.New(r.config())
	require.NoError(t, err)
	for i := 0; i < 2; i++ {
		stats, err := in.IngestAll(t.Context())
		require.NoError(t, err)
		require.Zero(t, stats.Applied)
		var at sql.NullString
		// A peer with an unfinished active frame has not finished delivering history.
		require.NoError(t, r.store.QueryRow(t.Context(), "SELECT baseline_at FROM decision_local_meta WHERE id=1").Scan(&at))
		require.False(t, at.Valid)
	}
}

func TestDecisionBaseline_RelayIncompleteDrain_LeavesBaselineUnset(t *testing.T) {
	for _, tc := range []string{"stalled", "quarantined"} {
		t.Run(tc, func(t *testing.T) {
			r := newPeerRig(t)
			r.publish(t, fleetKey, []byte("invalid relay event"))
			cfg := r.config()
			if tc == "stalled" {
				cfg.Keys = missingKey{}
			}
			in, err := ingest.New(cfg)
			require.NoError(t, err)
			stats, err := in.IngestAll(t.Context())
			require.NoError(t, err)
			require.Zero(t, stats.Applied)
			if tc == "stalled" {
				require.Len(t, stats.Stalls, 1)
				require.Zero(t, stats.Quarantined)
			} else {
				require.Empty(t, stats.Stalls)
				require.Equal(t, 1, stats.Quarantined)
			}
			var at sql.NullString
			// Neither drain completed the first catch-up.
			require.NoError(t, r.store.QueryRow(t.Context(), "SELECT baseline_at FROM decision_local_meta WHERE id=1").Scan(&at))
			require.False(t, at.Valid)
		})
	}
}
