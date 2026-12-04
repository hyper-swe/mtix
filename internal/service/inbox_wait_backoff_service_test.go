// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-339: an idle policy wait backs its tick off and still wakes in time.
package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// Story 1: over a 2.3 s idle wait a fixed 250 ms tick reads the change token
// about ten times; the backed-off tick reads it about four times. The inbox is
// asked nothing after the entry read and probe.
func TestInboxReadWait_IdleUnchangedDB_TokenReadsBackOff(t *testing.T) {
	b := newWatchBackend()
	svc := NewInboxService(b).WithInboxPolicy(eligibleNow())
	res, err := svc.InboxReadWait(t.Context(), "w", 2300*time.Millisecond, InboxReadOptions{})
	require.NoError(t, err)
	assert.Empty(t, res.Events)
	assert.Equal(t, 1, b.listCalls(), "the entry read only")
	assert.Equal(t, 1, b.countCalls(), "the entry probe only")
	assert.LessOrEqual(t, b.reads.Load(), int64(6), "entry token plus about three backed-off ticks, not ten")
}

// Story 3: an event that lands after the tick has backed off to its cap still
// wakes the wait within the documented two seconds (FR-19.4).
func TestInboxReadWait_EventAfterBackoffCap_WakesWithinTwoSeconds(t *testing.T) {
	b := newWatchBackend()
	svc := NewInboxService(b).WithInboxPolicy(eligibleNow())
	var wrote time.Time
	go func() {
		time.Sleep(2200 * time.Millisecond) // past 250+500+1000 ms: the tick is at its cap
		wrote = time.Now()
		b.add(sqlite.InboxEvent{Seq: 1, Body: "late"})
		b.ver.Add(1)
	}()
	res, err := svc.InboxReadWait(t.Context(), "w", 30*time.Second, InboxReadOptions{})
	require.NoError(t, err)
	require.Len(t, res.Events, 1)
	assert.Less(t, time.Since(wrote), 2*time.Second)
}
