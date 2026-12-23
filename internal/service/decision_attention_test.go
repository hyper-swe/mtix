// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestRefusalAttentionAcknowledgement(t *testing.T) {
	s, st := newTestDecisionService(t)
	s.cfg.MaxRefusals = func() int { return 1 }
	id := seed(t, st, nil)
	viewer := st.events[0].To
	a := seedAnswer(t, st, viewer, id, "approve", "")
	r, err := s.Outcome(t.Context(), OutcomeRequest{Ref: id, Author: "agent-a", RequestKey: "o1", Answer: a, Result: "refused", Refusal: &model.DecisionRefusal{Text: "not safe", Code: "unsafe"}})
	require.NoError(t, err)
	st.firstSeen = map[string]time.Time{r.EventID: testNow}
	require.True(t, flagsFor(t, s, id, viewer).NeedsAttention)
	require.NoError(t, s.AckAttention(t.Context(), id, viewer))
	require.False(t, flagsFor(t, s, id, viewer).NeedsAttention)
	echo := st.events[len(st.events)-1]
	echo.ID = "01800000-0000-7000-8000-000000000001"
	require.Less(t, echo.ID, r.EventID)
	st.events = append(st.events, echo)
	st.firstSeen[echo.ID] = testNow.Add(time.Second)
	require.False(t, flagsFor(t, s, id, viewer).NeedsAttention)
	a = seedAnswer(t, st, viewer, id, "approve", "second")
	v, err := s.Show(t.Context(), id, viewer)
	require.NoError(t, err)
	require.Equal(t, DecisionAnswered, v.Card.State)
	st.firstSeen[a] = testNow.Add(time.Minute)
	require.False(t, flagsFor(t, s, id, viewer).NeedsAttention)
	r, err = s.Outcome(t.Context(), OutcomeRequest{Ref: id, Author: "agent-a", RequestKey: "o2", Answer: a, Result: "refused", Refusal: &model.DecisionRefusal{Text: "not safe", Code: "unsafe"}})
	require.NoError(t, err)
	st.firstSeen[r.EventID] = testNow.Add(2 * time.Minute)
	require.True(t, flagsFor(t, s, id, viewer).NeedsAttention)
}
func TestAttentionIgnoresUnrelatedArrival(t *testing.T) {
	r, a, b := foldRequest("r"), foldAnswer("a", "yes"), foldAnswer("b", "no")
	b.Payload.RequestKey = a.Payload.RequestKey
	other := foldAnswer("x", "ok")
	rec := DecisionRecord{ID: "r", Events: []DecisionFoldEvent{r, a, b, other}, Acks: []DecisionAck{{Kind: "attention", By: "user-a", At: testNow}}, FirstSeen: map[string]time.Time{"b": testNow, "x": testNow.Add(time.Minute)}}
	req, c := foldRecord(rec)
	require.True(t, c.DuplicateKeyConflict)
	l := loaded{rec: rec, req: req, card: c}
	s, _ := newTestDecisionService(t)
	require.False(t, s.flags(l, "user-a").NeedsAttention)
	rec.FirstSeen["b"] = testNow.Add(time.Second)
	require.True(t, s.flags(l, "user-a").NeedsAttention)
}
