// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// MTIX-219.71: a question for a person with little background is raised, and
// the result says so. The full background counts; without one, the context.
func TestDecisionRaise_LittleBackground_IsReported(t *testing.T) {
	for _, tc := range []struct {
		name, context, answerable, key string
		want                           *DecisionBackgroundGap
	}{
		{"none", "", "user", "", &DecisionBackgroundGap{}},
		{"default addressee is a person", "", "", "", &DecisionBackgroundGap{}},
		{"399 in one paragraph", strings.Repeat("ü", 399), "user", "", &DecisionBackgroundGap{Characters: 399}},
		{"400 in one paragraph", strings.Repeat("ü", 400), "user", "", nil},
		{"399 after a long short text", strings.Repeat("s", 500) + "\n\n" + strings.Repeat("b", 399) + "\n ", "user", "k:1",
			&DecisionBackgroundGap{Characters: 399, Keyed: true}},
		{"400 after the short text", "Short.\n\n" + strings.Repeat("b", 400), "user", "", nil},
		{"an agent may answer", "", "any", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, st := newTestDecisionService(t)
			req := baseRequest()
			req.Context, req.AnswerableBy, req.Key = tc.context, tc.answerable, tc.key
			r := RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: "k1", Request: req}
			res, err := svc.Raise(context.Background(), r)
			require.NoError(t, err)
			require.Len(t, st.events, 1, "the decision is raised either way")
			require.Equal(t, tc.want, res.Background)

			again, err := svc.Raise(context.Background(), r)
			require.NoError(t, err)
			require.True(t, again.Idempotent)
			require.Nil(t, again.Background, "a repeat wrote nothing and warns of nothing")
		})
	}
}

func TestDecisionBackgroundGap_ToolWarning_NamesTheWayOut(t *testing.T) {
	const id = "01a25b82-32b3-7b4e-ae93-75704c53d9b0"
	free := DecisionBackgroundGap{Characters: 12}.ToolWarning(id)
	require.Contains(t, free, DecisionShortID(id)+" has little background (12 characters)")
	raise, withdraw := strings.Index(free, "raise again"), strings.Index(free, "withdraw")
	require.Positive(t, raise)
	require.Greater(t, withdraw, raise, "raise first: the person always has a card")
	require.Contains(t, free, "reason_code replaced")
	keyed := DecisionBackgroundGap{Keyed: true}.ToolWarning(id)
	require.Contains(t, keyed, "same key, a new request_key")
	require.NotContains(t, keyed, "withdraw")
}

// The answer stays with the text it was given on: a re-ask that changes only
// the background is another request (MTIX-219.71, guard).
func TestDecisionRaise_OnlyBackgroundChanged_KeepsAnswerOnOldCard(t *testing.T) {
	svc, _ := newTestDecisionService(t)
	ctx := context.Background()
	req := baseRequest()
	req.Key, req.Context = "k:bg", "Short.\n\nOld background."
	raise := func(key string) DecisionResult {
		t.Helper()
		res, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: key, Request: req})
		require.NoError(t, err)
		return res
	}
	first := raise("k1")
	_, err := ans(svc, first.DecisionID, "founder", "a1", okAnswer("approve"))
	require.NoError(t, err)
	req.Context = "Short.\n\nNew background."
	second := raise("k2")
	require.NotEqual(t, first.DecisionID, second.DecisionID)

	old, err := svc.Show(ctx, first.DecisionID, "founder")
	require.NoError(t, err)
	require.Equal(t, DecisionSuperseded, old.Card.State)
	require.Equal(t, "Short.\n\nOld background.", old.Request.Context)
	require.Len(t, old.Answers, 1)
	fresh, err := svc.Show(ctx, second.DecisionID, "founder")
	require.NoError(t, err)
	require.Equal(t, DecisionOpen, fresh.Card.State)
	require.Empty(t, fresh.Answers)
	_, err = ans(svc, first.DecisionID, "founder", "a2", okAnswer("directive"))
	wantCode(t, err, DecisionSupersededCode)
}
