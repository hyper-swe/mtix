// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-339: an idle parked InboxWait backs its tick off and still wakes in time.
package sqlite

import (
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// Story 1/2: over a 2.3 s idle wait a fixed 250 ms tick stats the token about
// ten times; the backed-off tick (250, 500, 1000 ms) stats it four times. No
// query runs after the entry read either way, whatever the board size.
func TestInboxWait_IdleUnchangedDB_TokenStatsBackOff(t *testing.T) {
	s := inboxWaitStore(t)
	reads, stats := countWaitReads(s), countTokenStats(s)
	events, err := s.InboxWait(t.Context(), "worker", 2300*time.Millisecond)
	require.NoError(t, err)
	assert.Empty(t, events)
	assert.EqualValues(t, 1, reads.Load(), "the entry query only")
	assert.LessOrEqual(t, stats.Load(), int64(6), "entry token plus about three backed-off ticks, not ten")
}

// Story 3: an event written after the tick has backed off to its cap still
// wakes the wait within the documented two seconds (FR-19.4).
func TestInboxWait_EventAfterBackoffCap_WakesWithinTwoSeconds(t *testing.T) {
	s := inboxWaitStore(t)
	writer, err := New(s.dbPath, slog.Default())
	require.NoError(t, err)
	defer func() { require.NoError(t, writer.Close()) }()
	out := startInboxWait(t.Context(), t, s, 0)
	time.Sleep(2200 * time.Millisecond) // past 250+500+1000 ms: the tick is at its cap
	began := time.Now()
	require.NoError(t, writer.SetAnnotations(t.Context(), "TEST-1", []model.Annotation{{
		ID: "late", Author: "sender", Text: "late event", Addressee: "worker", CreatedAt: inboxWaitTime(),
	}}))
	select {
	case result := <-out:
		require.NoError(t, result.err)
		require.Len(t, result.events, 1)
		assert.Less(t, time.Since(began), 2*time.Second)
	case <-time.After(10 * time.Second):
		t.Fatal("the backed-off wait did not wake for the new event")
	}
}
