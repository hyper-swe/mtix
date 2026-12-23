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

// TestDecisionRaise_LateRetryAfterReask_ReturnsFirstResult pins ADR-008
// section 4.5: a retry under the first request_key returns the first result
// even after a same-key re-ask superseded that request.
func TestDecisionRaise_LateRetryAfterReask_ReturnsFirstResult(t *testing.T) {
	svc, _ := realDecisionService(t, DecisionConfig{})
	ctx := context.Background()
	req := baseRequest()
	req.Key = "hs1:gate"
	first, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "k1", Request: req})
	require.NoError(t, err)
	req2 := baseRequest()
	req2.Key = "hs1:gate"
	req2.Question = "Merge it now?"
	second, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "k2", Request: req2})
	require.NoError(t, err)
	retry, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "k1", Request: req})
	require.NoError(t, err)
	require.Equal(t, first.EventID, retry.EventID)
	require.True(t, retry.Idempotent)
	// the retry wrote nothing: the re-ask is still the live request
	v, err := svc.Show(ctx, second.EventID, "founder")
	require.NoError(t, err)
	require.Equal(t, DecisionOpen, v.Card.State)
	// a retry of the re-ask under its own key also returns its first result
	retry2, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "k2", Request: req2})
	require.NoError(t, err)
	require.Equal(t, second.EventID, retry2.EventID)
}

// TestDecisionRaise_LateRetryWithDifferentContent_IsRefused keeps the other
// half of the key contract: the same key with different content is refused.
func TestDecisionRaise_LateRetryWithDifferentContent_IsRefused(t *testing.T) {
	svc, _ := realDecisionService(t, DecisionConfig{})
	ctx := context.Background()
	req := baseRequest()
	req.Key = "hs1:gate"
	_, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "k1", Request: req})
	require.NoError(t, err)
	req2 := baseRequest()
	req2.Key = "hs1:gate"
	req2.Question = "Merge it now?"
	_, err = svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "k2", Request: req2})
	require.NoError(t, err)
	req3 := baseRequest()
	req3.Key = "hs1:gate"
	req3.Question = "A third question?"
	_, err = svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "k1", Request: req3})
	wantCode(t, err, DecisionInvalidInput)
}

// TestDecisionWithdraw_KeyUsedByRaise_IsRefusedNotWritten pins story 6: a
// request_key the author already used for another kind is refused, so the card
// never lands in duplicate_key_conflict.
func TestDecisionWithdraw_KeyUsedByRaise_IsRefusedNotWritten(t *testing.T) {
	svc, _ := realDecisionService(t, DecisionConfig{})
	ctx := context.Background()
	id := raiseReal(t, svc, "k1", "Merge it?").EventID
	_, err := svc.Withdraw(ctx, WithdrawRequest{Ref: id, Author: "agent-a", RequestKey: "k1", Withdraw: model.DecisionWithdraw{ReasonCode: "moot"}})
	wantCode(t, err, DecisionInvalidInput)
	v, err := svc.Show(ctx, id, "founder")
	require.NoError(t, err)
	require.False(t, v.Card.DuplicateKeyConflict, "a key reused for another kind must not flag the card")
	require.Equal(t, DecisionOpen, v.Card.State)
}

// TestDecisionRaise_KeyUsedByWithdraw_IsRefused is the reverse direction: a
// raise under a key the author already used for a withdraw is refused.
func TestDecisionRaise_KeyUsedByWithdraw_IsRefused(t *testing.T) {
	svc, _ := realDecisionService(t, DecisionConfig{})
	ctx := context.Background()
	id := raiseReal(t, svc, "k1", "Merge it?").EventID
	_, err := svc.Withdraw(ctx, WithdrawRequest{Ref: id, Author: "agent-a", RequestKey: "w1", Withdraw: model.DecisionWithdraw{ReasonCode: "moot"}})
	require.NoError(t, err)
	req := baseRequest()
	req.Question = "Another question?"
	_, err = svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "w1", Request: req})
	wantCode(t, err, DecisionInvalidInput)
}

// TestDecisionShow_SupersederOnDeletedTicket_DoesNotSupersede pins ADR-008
// section 3.4 rule 4: an invalid superseder supersedes nothing, so the first
// request stays open when the re-ask's own ticket is deleted.
func TestDecisionShow_SupersederOnDeletedTicket_DoesNotSupersede(t *testing.T) {
	svc, st := realDecisionService(t, DecisionConfig{})
	ctx := context.Background()
	now := time.Now().UTC()
	require.NoError(t, st.CreateNode(ctx, &model.Node{ID: "MTIX-2", Project: "MTIX", Title: "t2", Status: model.StatusOpen,
		NodeType: model.NodeTypeEpic, Priority: model.PriorityMedium, Weight: 1, CreatedAt: now, UpdatedAt: now, ContentHash: "h2"}))
	req := baseRequest()
	req.Key = "hs1:gate"
	first, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "k1", Request: req})
	require.NoError(t, err)
	req2 := baseRequest()
	req2.Key = "hs1:gate"
	req2.Question = "Merge it on the other ticket?"
	second, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-2", To: "founder", RequestKey: "k2", Request: req2})
	require.NoError(t, err)
	v, err := svc.Show(ctx, first.EventID, "founder")
	require.NoError(t, err)
	require.Equal(t, DecisionSuperseded, v.Card.State, "a live superseder closes the first request")
	require.NoError(t, st.DeleteNode(ctx, "MTIX-2", false, "tester"))
	v2, err := svc.Show(ctx, second.EventID, "founder")
	require.NoError(t, err)
	require.Equal(t, DecisionInvalid, v2.Card.State)
	require.Equal(t, "ticket_deleted", v2.Card.InvalidReason)
	v, err = svc.Show(ctx, first.EventID, "founder")
	require.NoError(t, err)
	require.Equal(t, DecisionOpen, v.Card.State, "rule 4: an invalid superseder supersedes nothing")
	_, err = svc.Answer(ctx, AnswerRequest{Ref: first.EventID, Author: "founder", RequestKey: "a1", Answer: okAnswer("approve")})
	require.NoError(t, err, "a live request is answerable")
}
