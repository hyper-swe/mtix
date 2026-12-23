// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
)

// TestDecisionRetryKey_ReusedForAnotherDecision_IsRefusedNotReplayed pins the
// write-path request_key lookup (ADR-008 section 4.5): a key already used by the
// same author for a different decision must never return that decision's result,
// or a person's answer to the second card would be dropped without a trace.
func TestDecisionRetryKey_ReusedForAnotherDecision_IsRefusedNotReplayed(t *testing.T) {
	ctx := context.Background()
	t.Run("answer", func(t *testing.T) {
		svc, st := newTestDecisionService(t)
		a, b := seed(t, st, nil), seed(t, st, nil)
		_, err := ans(svc, a, "founder", "reused", okAnswer("approve"))
		require.NoError(t, err)
		before := len(st.events)
		_, err = ans(svc, b, "founder", "reused", okAnswer("approve"))
		wantCode(t, err, DecisionInvalidInput)
		require.Len(t, st.events, before, "nothing is written under a replayed key")
	})
	t.Run("outcome", func(t *testing.T) {
		svc, st := newTestDecisionService(t)
		a, b := seed(t, st, nil), seed(t, st, nil)
		aa, bb := seedAnswer(t, st, "founder", a, "approve", ""), seedAnswer(t, st, "founder", b, "approve", "")
		_, err := svc.Outcome(ctx, OutcomeRequest{Ref: a, Author: "agent-a", RequestKey: "reused", Answer: aa, Result: "applied"})
		require.NoError(t, err)
		_, err = svc.Outcome(ctx, OutcomeRequest{Ref: b, Author: "agent-a", RequestKey: "reused", Answer: bb, Result: "applied"})
		wantCode(t, err, DecisionInvalidInput)
	})
	t.Run("withdraw", func(t *testing.T) {
		svc, st := newTestDecisionService(t)
		a, b := seed(t, st, nil), seed(t, st, nil)
		_, err := svc.Withdraw(ctx, WithdrawRequest{Ref: a, Author: "agent-a", RequestKey: "reused"})
		require.NoError(t, err)
		_, err = svc.Withdraw(ctx, WithdrawRequest{Ref: b, Author: "agent-a", RequestKey: "reused"})
		wantCode(t, err, DecisionInvalidInput)
	})
}

// TestDecisionRaise_OnDeletedTicket_ReturnsTicketDeleted pins ADR-008 section
// 3.5 "Local writes": a raise is refused while the ticket's delete is held.
func TestDecisionRaise_OnDeletedTicket_ReturnsTicketDeleted(t *testing.T) {
	svc, st := newTestDecisionService(t)
	st.deleted = true
	_, err := svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: "k1", Request: baseRequest()})
	wantCode(t, err, DecisionTicketDeletedCode)
	require.Empty(t, st.events, "a refused raise stores nothing")
}

// TestDecisionHop_DefaultsToTriggerHopPlusOne pins ADR-008 section 3.4 (refusal
// loops): without an injected rule, answers, outcomes, withdraws and raises
// carry the process-carried trigger hop plus one, as every addressed send does.
func TestDecisionHop_DefaultsToTriggerHopPlusOne(t *testing.T) {
	cases := []struct {
		name, env string
		want      int64
	}{
		{"trigger hop 3 gives 4", "3", 4},
		{"trigger hop 0 gives 1", "0", 1},
		{"invalid env starts at 0", "x", 0},
		{"negative env starts at 0", "-2", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("MTIX_WAKE_HOP", c.env)
			st := &fakeDecisionStore{}
			svc, err := NewDecisionService(st, DecisionConfig{Now: func() time.Time { return testNow }})
			require.NoError(t, err)
			id := seed(t, st, func(r *model.DecisionRequest) { r.Links = nil })
			a := okAnswer("approve")
			a.OpenedLinks = nil
			_, err = ans(svc, id, "founder", "k", a)
			require.NoError(t, err)
			require.Equal(t, c.want, st.writes[0].Hop)
		})
	}
}

// TestDecisionHop_InjectedRuleWins keeps the injected rule authoritative.
func TestDecisionHop_InjectedRuleWins(t *testing.T) {
	t.Setenv("MTIX_WAKE_HOP", "9")
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	_, err := ans(svc, id, "founder", "k", okAnswer("approve"))
	require.NoError(t, err)
	require.Equal(t, int64(4), st.writes[0].Hop)
}
