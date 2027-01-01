// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-339: a re-read puts the backed-off tick of a parked InboxWait back to
// its minimum.
package sqlite

import (
	"context"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// A commit moves the token while the tick sits at its cap; the wait re-reads,
// finds nothing for its agent and parks again, and that park must start at the
// minimum tick, not at the cap it left (MTIX-339, FR-19.4). Inside a synctest
// bubble the clock is exact, so the gap between two ticks is the period the
// ticker really ran at: a skipped Reset shows as a wrong gap.
func TestInboxWait_TokenMovesAtBackoffCap_RestartsParkAtMinimumTick(t *testing.T) {
	s := inboxWaitStore(t)
	writer, err := New(s.dbPath, slog.Default())
	require.NoError(t, err)
	defer func() { require.NoError(t, writer.Close()) }()
	reads := countWaitReads(s)
	want := []time.Duration{
		InboxWaitTickFirst, 2 * InboxWaitTickFirst, InboxWaitTickMax, InboxWaitTickFirst, 2 * InboxWaitTickFirst,
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var steps []time.Duration
		var at []time.Time
		wrote := false
		s.onWaitTick = func(d time.Duration) {
			steps, at = append(steps, d), append(at, time.Now())
			if d == InboxWaitTickMax && !wrote {
				wrote = true
				require.NoError(t, writer.SetAnnotations(ctx, "TEST-1", []model.Annotation{{
					ID: "other", Author: "sender", Text: "not for the waiter", Addressee: "someone-else", CreatedAt: inboxWaitTime(),
				}}))
			}
			if len(steps) == len(want) {
				cancel()
			}
		}
		_, err := s.InboxWait(ctx, "worker", 0)
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, want, steps)
		for i := 0; i+1 < len(at); i++ {
			assert.Equal(t, steps[i], at[i+1].Sub(at[i]), "the tick after step %d ran at the period it set", i)
		}
	})
	assert.EqualValues(t, 2, reads.Load(), "the entry query and the re-read after the commit")
}
