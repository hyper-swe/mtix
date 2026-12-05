// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-339.2: what one idle minute of InboxReadWait costs the board database,
// and that the cost does not grow with the board (FR-19.4).
package service

import (
	"context"
	"database/sql"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

const (
	idleMinute      = time.Minute
	smallBoardNodes = 10
	largeBoardNodes = 2500
)

// minuteStore counts what an idle wait asks a real sqlite store: the full
// reads and counts of countingStore plus the change-token checks, so the whole
// per-minute cost is visible through the store's own capabilities.
type minuteStore struct {
	*countingStore
	tokens atomic.Int64
}

func (m *minuteStore) InboxChangeToken(ctx context.Context) (string, error) {
	m.tokens.Add(1)
	tok, err := m.Store.InboxChangeToken(ctx)
	if err != nil {
		return "", fmt.Errorf("minute store change token: %w", err)
	}
	return tok, nil
}

// idleMinuteCounts is what one simulated idle minute cost.
type idleMinuteCounts struct{ lists, counts, tokens int64 }

// seedMinuteBoard bulk-inserts n more nodes in ONE transaction, so a board of
// a few thousand nodes builds in a fraction of a second.
func seedMinuteBoard(t *testing.T, st *sqlite.Store, n int) {
	t.Helper()
	require.NoError(t, st.WithTx(t.Context(), func(tx *sql.Tx) error {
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

// seedHeldEvent files one event addressed to "w" and returns its seq: an event
// the caller already holds and has not acked, which keeps the wait at the 2 s
// full-read floor.
func seedHeldEvent(t *testing.T, st *sqlite.Store) int64 {
	t.Helper()
	require.NoError(t, st.SetAnnotations(t.Context(), "TEST-1", []model.Annotation{{
		ID: "held", Author: "sender", Text: "already delivered", Addressee: "w", CreatedAt: fixedClock(),
	}}))
	events, err := st.InboxList(t.Context(), "w")
	require.NoError(t, err)
	require.Len(t, events, 1)
	return events[0].Seq
}

// idleMinuteOnBoard runs one wait for a simulated minute against a real store
// holding the given number of extra nodes and reports what it cost. The wait is
// InboxReadWait on an empty inbox, or InboxReadWaitAfter past a held event.
func idleMinuteOnBoard(t *testing.T, nodes int, held bool) idleMinuteCounts {
	t.Helper()
	cs, _ := newRegisteredStore(t, fixedClock)
	seedMinuteBoard(t, cs.Store, nodes)
	var after int64
	if held {
		after = seedHeldEvent(t, cs.Store)
	}
	ms := &minuteStore{countingStore: cs}
	svc := NewInboxService(ms).WithInboxPolicy(eligibleNow())
	synctest.Test(t, func(t *testing.T) {
		ctx := sqlite.WithSessionTouch(context.Background(), realWaitTouch)
		began := time.Now()
		var err error
		if held {
			_, err = svc.InboxReadWaitAfter(ctx, "w", after, idleMinute, InboxReadOptions{})
		} else {
			_, err = svc.InboxReadWait(ctx, "w", idleMinute, InboxReadOptions{})
		}
		require.NoError(t, err)
		assert.Equal(t, idleMinute, time.Since(began), "the wait ran the whole simulated minute")
	})
	return idleMinuteCounts{lists: cs.lists.Load(), counts: cs.counts.Load(), tokens: ms.tokens.Load()}
}

// MTIX-339.2 (review S3, F1): over one idle minute the full reads stay within
// the safety floor and the token checks within the tick schedule, and both are
// EQUAL on a small board and on one of a few thousand nodes: the idle cost is
// independent of board size. The tick backs off 250 ms, 500 ms, 1 s and then
// holds at a 1 s cap BY DESIGN (the MTIX-339 story text said toward 2 s; review
// F1 settled it at 1 s so a new event wakes within the documented two seconds).
// An empty inbox on a backend with a token waits for the one-minute safety
// floor; a held, unacked event keeps the 2 s full-read floor and the minimum
// tick, since eligibility can move outside the database (MTIX-245).
func TestInboxReadWait_IdleMinute_CostIsBoundedAndIndependentOfBoardSize(t *testing.T) {
	tests := []struct {
		name                         string
		held                         bool
		maxLists, maxCounts, maxToks int64
		minToks                      int64
	}{
		{
			name: "empty inbox waits for the one-minute safety floor",
			// LITERAL bounds from the documented schedule, never from the production
			// constants they guard (a mutated constant must fail here, not move its
			// own bound). 60 s safety floor: only the entry read; the next safety
			// read would fall at the wait's own end.
			maxLists: 1,
			// One probe per full read, plus one count for the entry session touch.
			maxCounts: 3,
			// Idle minute with the 1 s cap: entry check, ticks of 250, 500 and
			// 1000 ms, then 1 s ticks: 1 + 3 + 60 = at most 64 stat checks.
			maxToks: 64,
			// Lower bound: a cap removed (ticks doubling without limit) would check
			// the token only about 8 times; the 1 s cap holds it near 62.
			minToks: 60,
		},
		{
			name: "held event keeps the two-second full-read floor",
			held: true,
			// LITERAL bounds: 2 s full-read floor over 60 s with a held event is the
			// entry read plus 30, at most 31 lists.
			maxLists: 31,
			// A probe per full read plus one count for the entry session touch.
			maxCounts: 33,
			// 250 ms minimum tick over 60 s is 240 ticks. A tick that runs a full
			// read takes no tick token (the probe replaces it), so the real total
			// is about 240 (measured 240), not ticks plus probes: any extra stat
			// check a minute must fail.
			maxToks: 240,
			minToks: 230, // the minimum tick holds: backoff must not engage while held
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			small := idleMinuteOnBoard(t, smallBoardNodes, tt.held)
			large := idleMinuteOnBoard(t, largeBoardNodes, tt.held)
			t.Logf("idle minute: small %+v large %+v", small, large)
			for name, got := range map[string]idleMinuteCounts{"small": small, "large": large} {
				assert.LessOrEqual(t, got.lists, tt.maxLists, "%s board: full reads per minute", name)
				assert.LessOrEqual(t, got.counts, tt.maxCounts, "%s board: counts per minute", name)
				assert.LessOrEqual(t, got.tokens, tt.maxToks, "%s board: token checks per minute", name)
				assert.GreaterOrEqual(t, got.tokens, tt.minToks, "%s board: the wait did check the token on schedule", name)
			}
			assert.Equal(t, small, large, "the idle cost must not depend on the board size")
		})
	}
}
