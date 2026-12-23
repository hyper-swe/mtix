// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

func TestAnswer_AfterOwnAnswerWasRefused_IsRecordedAsANewAnswer(t *testing.T) {
	for _, option := range []string{"approve", "amend"} {
		t.Run(option, func(t *testing.T) {
			svc, st := newTestDecisionService(t)
			id := seed(t, st, nil)
			first := seedAnswer(t, st, "founder", id, "approve", "ok")
			seedEvent(t, st, "agent-a", "founder", model.DecisionPayload{
				DecisionHeader: model.DecisionHeader{V: 1, Kind: "outcome", RequestKey: "refusal"}, Target: id,
				DecisionOutcome: &model.DecisionOutcome{Answer: first, Result: "refused", SeenAnswers: []string{first}, Refusal: &model.DecisionRefusal{Text: "Try again"}}})
			before, err := svc.Show(t.Context(), id, "founder")
			require.NoError(t, err)
			require.Contains(t, before.Card.RefusedAnswers, first)
			res, err := ans(svc, id, "founder", "second", okAnswer(option))
			require.NoError(t, err)
			require.False(t, res.Idempotent)
			require.NotEmpty(t, res.EventID)
			require.NotEqual(t, first, res.EventID)
			require.Equal(t, DecisionAnswered, res.State)
			require.Len(t, st.writes, 1)
			require.Equal(t, "founder", st.writes[0].Author)
		})
	}
}
