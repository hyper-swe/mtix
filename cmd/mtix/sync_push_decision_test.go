// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"database/sql"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

func TestMarkPushedDecisionRetry(t *testing.T) {
	ctx := t.Context()
	s, err := sqlite.New(filepath.Join(t.TempDir(), "push.db"), slog.Default())
	require.NoError(t, err)
	defer func() { require.NoError(t, s.Close()) }()
	const id = "legacy-request"
	// Seed a historical request and build its local projection before acceptance.
	require.NoError(t, s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO sync_events(event_id,project_prefix,node_id,op_type,payload,author_id,created_at,wall_clock_ts,lamport_clock,vector_clock,author_machine_hash,sync_status)
 VALUES(?,'MTIX','MTIX-1','comment',?,'agent','2026-01-01',0,0,'{}','','pending')`, id, `{"to":"reader","body":"Ship?","decision":{"kind":"request","v":1,"request_key":"ship","question":"Ship?","ticket":{"uid":"u","ancestors":[],"paths":["MTIX-1"],"path_match":[true],"truncated":false}}}`)
		return err
	}))
	require.NoError(t, s.ReindexDecisions(ctx))
	for range 2 {
		require.NoError(t, markPushed(ctx, s, []string{id, "unknown", id}))
		var count int
		// Both the immutable ID and the scan witness survive an acknowledgement retry.
		require.NoError(t, s.QueryRow(ctx, `SELECT count(*) FROM decision_index i JOIN sync_events e ON i.decision_id=e.event_id
 JOIN decision_index_meta m ON m.watermark_event_id=e.event_id WHERE e.sync_status='pushed' AND i.state='open' AND i.decision_id=?`, id).Scan(&count))
		require.Equal(t, 1, count)
	}
}
