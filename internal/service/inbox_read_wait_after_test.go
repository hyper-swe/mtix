// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-339.1: a wait past a seq does not end for an event the caller already holds.
package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// An unacked event the caller already holds does not end a wait past its seq:
// the wait parks to its timeout. A wait that holds events keeps the 2 s
// full-read floor of MTIX-245 (eligibility can move outside the database), so
// over idleWaitLong it reads at entry and once at the floor, never per tick
// (MTIX-339.1, FR-19.4). InboxReadWait would have returned at once.
func TestInboxReadWaitAfter_HeldSeqUnchangedDB_ParksToTimeoutWithBoundedReads(t *testing.T) {
	b := newWatchBackend()
	b.add(sqlite.InboxEvent{Seq: 1, Body: "held"})
	svc := NewInboxService(b).WithInboxPolicy(eligibleNow())
	began := time.Now()
	res, err := svc.InboxReadWaitAfter(t.Context(), "w", 1, idleWaitLong, InboxReadOptions{})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, time.Since(began), idleWaitLong, "the held event did not end the wait")
	require.Len(t, res.Events, 1, "the timeout returns the last read, as InboxReadWait does")
	assert.LessOrEqual(t, b.listCalls(), 2, "entry read plus one floor read, no per-tick loop")
	assert.LessOrEqual(t, b.countCalls(), 2, "entry probe plus one floor probe")
}

// A NEW event past the seq ends the wait within the documented wake latency
// while the older unacked one is still held.
func TestInboxReadWaitAfter_NewEventWhileHeld_WakesWithin2s(t *testing.T) {
	b := newWatchBackend()
	b.add(sqlite.InboxEvent{Seq: 1, Body: "held"})
	svc := NewInboxService(b).WithInboxPolicy(eligibleNow())
	go func() {
		time.Sleep(400 * time.Millisecond)
		b.add(sqlite.InboxEvent{Seq: 2, Body: "new"})
		b.ver.Add(1)
	}()
	began := time.Now()
	res, err := svc.InboxReadWaitAfter(t.Context(), "w", 1, 30*time.Second, InboxReadOptions{})
	require.NoError(t, err)
	require.Len(t, res.Events, 2, "the whole unacked inbox is returned")
	assert.EqualValues(t, 2, res.Events[1].Seq)
	assert.Less(t, time.Since(began), 2*time.Second)
}

// With after = 0 the wait is InboxReadWait: any eligible event ends it at once.
func TestInboxReadWaitAfter_ZeroAfter_ReturnsPendingAtOnce(t *testing.T) {
	b := newWatchBackend()
	b.add(sqlite.InboxEvent{Seq: 1, Body: "pending"})
	svc := NewInboxService(b).WithInboxPolicy(eligibleNow())
	res, err := svc.InboxReadWaitAfter(t.Context(), "w", 0, time.Minute, InboxReadOptions{})
	require.NoError(t, err)
	require.Len(t, res.Events, 1)
}

// A negative timeout is refused as the plain wait refuses it.
func TestInboxReadWaitAfter_NegativeTimeout_ReturnsInvalidInput(t *testing.T) {
	svc := NewInboxService(newWatchBackend()).WithInboxPolicy(eligibleNow())
	_, err := svc.InboxReadWaitAfter(t.Context(), "w", 0, -time.Second, InboxReadOptions{})
	require.Error(t, err)
}
