// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-339.1: InboxWaitAfter does not end for an event the caller already holds.
package sqlite

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

func TestInboxWaitAfter_HeldEvent_ParksUntilNewEventThenReturnsBoth(t *testing.T) {
	s := inboxWaitStore(t)
	require.NoError(t, s.SetAnnotations(t.Context(), "TEST-1", []model.Annotation{{
		ID: "held", Author: "sender", Text: "Held", Addressee: "worker", CreatedAt: inboxWaitTime(),
	}}))
	held, err := s.InboxList(t.Context(), "worker")
	require.NoError(t, err)
	require.Len(t, held, 1)
	reads := countWaitReads(s)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := make(chan inboxWaitOutcome, 1)
	go func() {
		events, werr := s.InboxWaitAfter(ctx, "worker", held[0].Seq, 0)
		out <- inboxWaitOutcome{events, werr}
	}()
	requireInboxStillWaiting(t, out) // the unacked event it holds does not end the wait
	assert.EqualValues(t, 1, reads.Load(), "one entry read, none per tick")

	writer, err := New(s.dbPath, slog.Default())
	require.NoError(t, err)
	defer func() { require.NoError(t, writer.Close()) }()
	require.NoError(t, writer.SetAnnotations(t.Context(), "TEST-1", []model.Annotation{
		{ID: "held", Author: "sender", Text: "Held", Addressee: "worker", CreatedAt: inboxWaitTime()},
		{ID: "fresh", Author: "sender", Text: "Fresh", Addressee: "worker", CreatedAt: inboxWaitTime()},
	}))
	select {
	case res := <-out:
		require.NoError(t, res.err)
		require.Len(t, res.events, 2, "the whole unacked inbox is returned, as InboxWait returns it")
		assert.Greater(t, res.events[len(res.events)-1].Seq, held[0].Seq)
	case <-time.After(5 * time.Second):
		t.Fatal("a new event did not end the wait")
	}
}

func TestInboxWaitAfter_Cancelled_ReturnsPromptlyWithCanceled(t *testing.T) {
	s := inboxWaitStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(100*time.Millisecond, cancel)
	events, err := s.InboxWaitAfter(ctx, "worker", 7, 0)
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, events)
}

func TestInboxWaitAfter_ZeroAfterAndNegativeTimeout_MatchInboxWait(t *testing.T) {
	s := inboxWaitStore(t)
	require.NoError(t, s.SetAnnotations(t.Context(), "TEST-1", []model.Annotation{{
		ID: "pending", Author: "sender", Text: "Pending", Addressee: "worker", CreatedAt: inboxWaitTime(),
	}}))
	events, err := s.InboxWaitAfter(t.Context(), "worker", 0, time.Minute)
	require.NoError(t, err)
	require.Len(t, events, 1, "after 0 returns a pending event at once")
	_, err = s.InboxWaitAfter(t.Context(), "worker", 0, -time.Second)
	require.ErrorIs(t, err, model.ErrInvalidInput)
}
