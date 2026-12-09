// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/store/postgres/transport"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

func TestDecisionBaseline_HubCompletion(t *testing.T) {
	for _, boundary := range []string{"clone", "catch-up", "reseed"} {
		t.Run(boundary, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "board.db")
			s, err := sqlite.New(path, slog.Default())
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, s.Close()) })
			db, err := sql.Open("sqlite", path)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			if boundary == "reseed" {
				historical := remoteCreateAt(t, "TEST-9", 1)
				require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error { return s.IdempotentApply(t.Context(), tx, historical) }))
				require.NoError(t, sqlite.DiscardLocal(t.Context(), s, filepath.Dir(path)))
			}
			var before sql.NullString
			// Opening, receiving a page, and discarding history are all earlier than completion.
			require.NoError(t, db.QueryRow("SELECT baseline_at FROM decision_local_meta WHERE id=1").Scan(&before))
			require.False(t, before.Valid)
			var first string
			for i := 0; i < 2; i++ {
				if boundary == "clone" {
					_, _, err = cloneLoop(t.Context(), io.Discard, &fakeLateHub{}, s, transport.PullCursor{}, 100)
				} else {
					_, err = pullThenSweep(t.Context(), testIngest(io.Discard), &fakeLateHub{hubNows: []time.Time{sweepHubT1}}, s, transport.PullCursor{}, 100)
				}
				require.NoError(t, err)
				var at string
				// An empty successful boundary establishes the baseline exactly once.
				require.NoError(t, db.QueryRow("SELECT baseline_at FROM decision_local_meta WHERE id=1").Scan(&at))
				if i == 0 {
					first = at
				} else {
					require.Equal(t, first, at)
				}
			}
		})
	}
}

func TestDecisionBaseline_IncompleteHead(t *testing.T) {
	for _, boundary := range []string{"clone", "pull"} {
		t.Run(boundary, func(t *testing.T) {
			s, err := sqlite.New(filepath.Join(t.TempDir(), "partial.db"), slog.Default())
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, s.Close()) })
			hub := &exchangeTestHub{fakeLateHub: &fakeLateHub{hubNows: []time.Time{sweepHubT1}}, emptyMore: true}
			if boundary == "clone" {
				_, _, err = cloneLoop(t.Context(), io.Discard, hub, s, transport.PullCursor{}, 10)
			} else {
				_, err = pullThenSweep(t.Context(), testIngest(nil), hub, s, transport.PullCursor{}, 10)
			}
			require.NoError(t, err)
			var at sql.NullString
			// An empty batch with more pages promised is not the hub head.
			require.NoError(t, s.QueryRow(t.Context(), "SELECT baseline_at FROM decision_local_meta WHERE id=1").Scan(&at))
			require.False(t, at.Valid)
		})
	}
}
