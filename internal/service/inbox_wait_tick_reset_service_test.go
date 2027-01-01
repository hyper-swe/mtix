// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-339: a change or a re-read puts the backed-off tick back to its minimum.
package service

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// tickLog records every tick the park sets and when. Inside a synctest bubble
// the clock is exact, so the gap between two records is the period the ticker
// really ran at, which pins the Reset itself and not only the schedule.
type tickLog struct {
	steps []time.Duration
	at    []time.Time
}

func (l *tickLog) add(d time.Duration) int {
	l.steps = append(l.steps, d)
	l.at = append(l.at, time.Now())
	return len(l.steps)
}

// wantResetSteps is the tick schedule of a wait that backs off to its cap and
// is then put back to the minimum: 250 ms, 500 ms, 1 s, 250 ms, then 500 ms.
var wantResetSteps = []time.Duration{
	sqlite.InboxWaitTickFirst, 2 * sqlite.InboxWaitTickFirst, sqlite.InboxWaitTickMax,
	sqlite.InboxWaitTickFirst, 2 * sqlite.InboxWaitTickFirst,
}

// requireTickerFollowedSteps asserts the schedule and that each tick arrived
// exactly the step before it set: a Reset that was skipped leaves the ticker at
// its old period and shows as a wrong gap.
func requireTickerFollowedSteps(t *testing.T, l *tickLog) {
	t.Helper()
	require.Equal(t, wantResetSteps, l.steps)
	for i := 0; i+1 < len(l.at); i++ {
		assert.Equal(t, l.steps[i], l.at[i+1].Sub(l.at[i]), "the tick after step %d ran at the period it set", i)
	}
}

// A commit that moves the token without moving any count (another agent's
// write) is seen while the tick sits at its cap; the next tick must be the
// minimum again, so a following event is not left waiting a full second
// (MTIX-339, FR-19.4).
func TestInboxReadWait_TokenMovesAtBackoffCap_ResetsTickToMinimum(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newWatchBackend()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		svc := NewInboxService(b).WithInboxPolicy(eligibleNow())
		var l tickLog
		moved := false
		svc.onWaitTick = func(d time.Duration) {
			n := l.add(d)
			if d == sqlite.InboxWaitTickMax && !moved {
				moved = true
				b.ver.Add(1) // lands while the tick is at its cap; no count moves
			}
			if n == len(wantResetSteps) {
				cancel()
			}
		}
		_, err := svc.InboxReadWait(ctx, "w", 0, InboxReadOptions{})
		require.ErrorIs(t, err, context.Canceled)
		requireTickerFollowedSteps(t, &l)
		assert.Equal(t, 1, b.listCalls(), "the unrelated commit cost no full read")
	})
}

// A re-read that is due (here the safety floor, driven by the injected
// monotonic clock) re-enters the park after the tick backed off; the park must
// start at the minimum again, not at the cap it left (MTIX-339, FR-19.4).
func TestInboxReadWait_ReReadAfterBackoff_StartsParkAtMinimumTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newWatchBackend()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var skew atomic.Int64
		base := time.Now()
		svc := NewInboxService(b).WithInboxPolicy(eligibleNow()).
			WithWaitMonotonic(func() time.Time { return base.Add(time.Duration(skew.Load())) })
		var l tickLog
		jumped := false
		svc.onWaitTick = func(d time.Duration) {
			n := l.add(d)
			if d == sqlite.InboxWaitTickMax && !jumped {
				jumped = true
				skew.Store(int64(inboxSafetyFloor + time.Second)) // the next tick finds the safety read due
			}
			if n == len(wantResetSteps) {
				cancel()
			}
		}
		_, err := svc.InboxReadWait(ctx, "w", 0, InboxReadOptions{})
		require.ErrorIs(t, err, context.Canceled)
		requireTickerFollowedSteps(t, &l)
		assert.Equal(t, 2, b.listCalls(), "the entry read and the due safety read")
	})
}
