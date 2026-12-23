// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestAnswerOnlyOpenRechecksAfterFenceMoves(t *testing.T) {
	a, b, path := twoProcessBoard(t, DecisionConfig{})
	req := baseRequest()
	req.Answerers = []string{"b"}
	ctx := t.Context()
	raised, err := a.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "r", Request: req})
	require.NoError(t, err)
	v, err := b.Show(ctx, raised.EventID, "b")
	require.NoError(t, err)
	first := AnswerRequest{Ref: v.ID, Author: "founder", RequestKey: "a1", Answer: okAnswer("approve"), OnlyOpen: true}
	second := AnswerRequest{Ref: v.ID, Author: "b", RequestKey: "a2", Answer: okAnswer("amend"), OnlyOpen: true, Confirmed: &v}
	var stored DecisionResult
	var ea, eb error
	inOrder(t, a, b, func() { stored, ea = a.Answer(ctx, first) }, func() { _, eb = b.Answer(ctx, second) })
	require.NoError(t, ea)
	wantCode(t, eb, DecisionConflict)
	require.ErrorContains(t, eb, "answered elsewhere by founder: approve")
	require.Equal(t, 1, journalKinds(t, path, "answer"))
	replay, err := a.Answer(ctx, first)
	require.NoError(t, err)
	require.Equal(t, stored.EventID, replay.EventID)
	require.NotNil(t, replay.Repeat)
	require.True(t, replay.Repeat.KeyReplay)
	second.OnlyOpen = false
	result, err := b.Answer(ctx, second)
	require.NoError(t, err)
	require.Equal(t, DecisionConflicted, result.State)
}
