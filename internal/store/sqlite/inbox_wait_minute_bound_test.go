// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-339.2: what one idle minute of Store.InboxWait costs the board
// database, and that the cost does not grow with the board (FR-19.4).
package sqlite

import (
	"context"
	"database/sql"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

const (
	idleMinute      = time.Minute
	smallBoardNodes = 10
	largeBoardNodes = 2500
)

// idleMinuteCounts is what one simulated idle minute cost: the queries the wait
// ran and the stat-token checks it made.
type idleMinuteCounts struct{ reads, stats int64 }

// seedMinuteBoard bulk-inserts n more nodes in ONE transaction, so a board of
// a few thousand nodes builds in a fraction of a second.
func seedMinuteBoard(t *testing.T, s *Store, n int) {
	t.Helper()
	require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
		// Fixture, not production SQL: one parameterized statement inserts n
		// root nodes (ids BIG-000000..) in this one transaction.
		_, err := tx.ExecContext(t.Context(), minuteBoardSQL, n-1)
		return err
	}))
}

// minuteBoardSQL generates the extra board nodes of seedMinuteBoard from a
// recursive series, so building a few thousand of them is one statement.
const minuteBoardSQL = `WITH RECURSIVE seq(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM seq WHERE i < ?)
	INSERT INTO nodes (id, depth, seq, project, title, node_type, status, weight, content_hash, created_at, updated_at)
	SELECT printf('BIG-%06d', i), 0, i, 'BIG', printf('node %d', i), 'epic', 'open', 1, 'h',
		'2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z' FROM seq`

// seedHeldEvent files one event for "worker" and returns its seq: an event the
// caller already holds and has not acked.
func seedHeldEvent(t *testing.T, s *Store) int64 {
	t.Helper()
	require.NoError(t, s.SetAnnotations(t.Context(), "TEST-1", []model.Annotation{{
		ID: "held", Author: "sender", Text: "already delivered", Addressee: "worker", CreatedAt: inboxWaitTime(),
	}}))
	events, err := s.InboxList(t.Context(), "worker")
	require.NoError(t, err)
	require.Len(t, events, 1)
	return events[0].Seq
}

// idleMinuteOnBoard runs one wait for a simulated minute on a store holding the
// given number of extra nodes and reports what it cost. The wait is InboxWait
// on an empty inbox, or InboxWaitAfter past a held event.
func idleMinuteOnBoard(t *testing.T, nodes int, held bool) idleMinuteCounts {
	t.Helper()
	s := inboxWaitStore(t)
	seedMinuteBoard(t, s, nodes)
	var after int64
	if held {
		after = seedHeldEvent(t, s)
	}
	reads, stats := countWaitReads(s), countTokenStats(s)
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		var err error
		if held {
			_, err = s.InboxWaitAfter(context.Background(), "worker", after, idleMinute)
		} else {
			_, err = s.InboxWait(context.Background(), "worker", idleMinute)
		}
		require.NoError(t, err)
		assert.Equal(t, idleMinute, time.Since(began), "the wait ran the whole simulated minute")
	})
	return idleMinuteCounts{reads: reads.Load(), stats: stats.Load()}
}

// MTIX-339.2 (review S3, F1): over one idle minute the queries stay within the
// safety floor and the token stats within the tick schedule, and both are EQUAL
// on a small board and on one of a few thousand nodes: the idle cost is
// independent of board size. The tick backs off 250 ms, 500 ms, 1 s and then
// holds at a 1 s cap BY DESIGN (the MTIX-339 story text said toward 2 s; review
// F1 settled it at 1 s so a new event wakes within the documented two seconds).
// An empty inbox, and an inbox whose events the caller already holds, both park
// on the change token with no query until the one-minute safety floor.
func TestInboxWait_IdleMinute_CostIsBoundedAndIndependentOfBoardSize(t *testing.T) {
	tests := []struct {
		name               string
		held               bool
		maxReads, maxStats int64
		minStats           int64
	}{
		// LITERAL bounds from the documented schedule, never from the production
		// constants they guard. Reads: 60 s safety floor, only the entry read (the
		// next would fall at the wait's own end) = 1. Stats: 1 s cap, entry check
		// + ticks of 250, 500 and 1000 ms + 1 s ticks, 1 + 3 + 60 = at most 64; at
		// least 60, because a cap removed (unbounded doubling) checks only ~8 times.
		{"empty inbox, InboxWait", false, 1, 64, 60},
		{"held event, InboxWaitAfter past it", true, 1, 64, 60},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			small := idleMinuteOnBoard(t, smallBoardNodes, tt.held)
			large := idleMinuteOnBoard(t, largeBoardNodes, tt.held)
			t.Logf("idle minute: small %+v large %+v", small, large)
			for name, got := range map[string]idleMinuteCounts{"small": small, "large": large} {
				assert.LessOrEqual(t, got.reads, tt.maxReads, "%s board: queries per minute", name)
				assert.LessOrEqual(t, got.stats, tt.maxStats, "%s board: token stats per minute", name)
				assert.GreaterOrEqual(t, got.stats, tt.minStats, "%s board: the wait did check the token on schedule", name)
			}
			assert.Equal(t, small, large, "the idle cost must not depend on the board size")
		})
	}
}
