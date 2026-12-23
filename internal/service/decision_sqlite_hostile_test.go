// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestDecisionSQLiteRaise_OnDeletedTicket_ReturnsTicketDeleted runs ADR-008
// section 3.5 against the real journal: once the ticket's delete is held, a
// raise is refused, and the card raised earlier turns invalid for answers.
func TestDecisionSQLiteRaise_OnDeletedTicket_ReturnsTicketDeleted(t *testing.T) {
	svc, st := realDecisionService(t, DecisionConfig{})
	ctx := context.Background()
	before := raiseReal(t, svc, "k1", "Merge it?")
	require.NoError(t, st.DeleteNode(ctx, "MTIX-1", false, "admin"))

	req := baseRequest()
	req.Question = "Merge it after the delete?"
	_, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "k2", Request: req})
	wantCode(t, err, DecisionTicketDeletedCode)

	_, err = svc.Answer(ctx, AnswerRequest{Ref: before.EventID, Author: "founder", RequestKey: "a1", Answer: okAnswer("approve")})
	wantCode(t, err, DecisionTicketDeletedCode)
}

// TestDecisionSQLiteHostile_ForgedWritesChangeNothing is the acceptance 3 pair
// on the real journal: a forged withdraw and outcome (author is not the asker),
// a forged answer under the asker's own id, and a replayed request_key each
// leave the card open with exactly the events it had.
func TestDecisionSQLiteHostile_ForgedWritesChangeNothing(t *testing.T) {
	svc, _ := realDecisionService(t, DecisionConfig{})
	ctx := context.Background()
	a := raiseReal(t, svc, "k1", "First?")
	b := raiseReal(t, svc, "k2", "Second?")
	events := func(id string) int {
		v, err := svc.Show(ctx, id, "")
		require.NoError(t, err)
		require.Equal(t, DecisionOpen, v.Card.State)
		return len(v.Events)
	}
	want := events(a.EventID)

	_, err := svc.Withdraw(ctx, WithdrawRequest{Ref: a.EventID, Author: "founder", RequestKey: "w1"})
	wantCode(t, err, DecisionNotAsker)
	_, err = svc.Withdraw(ctx, WithdrawRequest{Ref: a.EventID, Author: "stranger", RequestKey: "w2"})
	wantCode(t, err, DecisionNotAsker)
	_, err = svc.Outcome(ctx, OutcomeRequest{Ref: a.EventID, Author: "founder", RequestKey: "o1", Answer: b.EventID, Result: "applied"})
	wantCode(t, err, DecisionNotAsker)
	_, err = svc.Answer(ctx, AnswerRequest{Ref: a.EventID, Author: "agent-a", RequestKey: "a1", Answer: okAnswer("approve")})
	wantCode(t, err, DecisionSelfAnswer)
	_, err = svc.Answer(ctx, AnswerRequest{Ref: a.EventID, Author: "stranger", RequestKey: "a2", Answer: okAnswer("approve")})
	wantCode(t, err, DecisionNotAnAnswerer)
	require.Equal(t, want, events(a.EventID), "refusals write nothing")

	first, err := svc.Answer(ctx, AnswerRequest{Ref: a.EventID, Author: "founder", RequestKey: "reused", Answer: okAnswer("approve")})
	require.NoError(t, err)
	_, err = svc.Answer(ctx, AnswerRequest{Ref: b.EventID, Author: "founder", RequestKey: "reused", Answer: okAnswer("approve")})
	wantCode(t, err, DecisionInvalidInput)
	again, err := svc.Answer(ctx, AnswerRequest{Ref: a.EventID, Author: "founder", RequestKey: "reused", Answer: okAnswer("approve")})
	require.NoError(t, err)
	require.True(t, again.Idempotent)
	require.Equal(t, first.EventID, again.EventID)
	vb, err := svc.Show(ctx, b.EventID, "")
	require.NoError(t, err)
	require.Equal(t, DecisionOpen, vb.Card.State, "the replayed key did not answer card b")
}
