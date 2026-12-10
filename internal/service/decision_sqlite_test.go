// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

func realDecisionService(t *testing.T, cfg DecisionConfig) (*DecisionService, *sqlite.Store) {
	t.Helper()
	st, err := sqlite.New(filepath.Join(t.TempDir(), "decisions.db"), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	now := time.Now().UTC()
	require.NoError(t, st.CreateNode(context.Background(), &model.Node{ID: "MTIX-1", Project: "MTIX", Title: "t", Status: model.StatusOpen,
		NodeType: model.NodeTypeEpic, Priority: model.PriorityMedium, Weight: 1, CreatedAt: now, UpdatedAt: now, ContentHash: "h"}))
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	svc, err := NewDecisionService(NewSQLiteDecisionStore(st), cfg)
	require.NoError(t, err)
	return svc, st
}

func raiseReal(t *testing.T, svc *DecisionService, key, question string) DecisionResult {
	t.Helper()
	req := baseRequest()
	req.Question = question
	res, err := svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: key, Request: req})
	require.NoError(t, err)
	return res
}

func inboxHas(t *testing.T, st *sqlite.Store, agent, eventID string) bool {
	t.Helper()
	events, err := st.InboxList(context.Background(), agent)
	require.NoError(t, err)
	for _, e := range events {
		if e.EventID == eventID {
			return true
		}
	}
	return false
}

func TestDecisionSQLiteLifecycle(t *testing.T) {
	svc, st := realDecisionService(t, DecisionConfig{})
	ctx := context.Background()
	raised := raiseReal(t, svc, "k1", "Merge it?")
	require.Equal(t, DecisionOpen, raised.State)
	view, err := svc.Show(ctx, DecisionShortID(raised.EventID), "founder")
	require.NoError(t, err)
	require.Equal(t, raised.EventID, view.ID, "short id resolves")
	require.NotEmpty(t, view.Request.Ticket.UID, "ticket filled from the journal")
	require.NotNil(t, view.RaisedAt)
	require.True(t, inboxHas(t, st, "founder", raised.EventID), "the request reaches the addressee inbox")

	ans, err := svc.Answer(ctx, AnswerRequest{Ref: raised.EventID, Author: "founder", RequestKey: "a1", Answer: okAnswer("approve")})
	require.NoError(t, err)
	require.Equal(t, DecisionAnswered, ans.State)
	require.False(t, inboxHas(t, st, "founder", raised.EventID), "answering acks the request in the same transaction")
	view, err = svc.Show(ctx, raised.EventID, "founder")
	require.NoError(t, err)
	require.False(t, view.Flags.AnsweredAsYouElsewhere, "the write is recorded in decision_local_writes")
	require.Len(t, view.Answers, 1)

	retry, err := svc.Answer(ctx, AnswerRequest{Ref: raised.EventID, Author: "founder", RequestKey: "a1", Answer: okAnswer("approve")})
	require.NoError(t, err)
	require.True(t, retry.Idempotent)
	require.Equal(t, ans.EventID, retry.EventID)

	out, err := svc.Outcome(ctx, OutcomeRequest{Ref: raised.EventID, Author: "agent-a", RequestKey: "o1", Answer: ans.EventID, Result: "applied"})
	require.NoError(t, err)
	require.Equal(t, DecisionApplied, out.State)
	view, err = svc.Show(ctx, raised.EventID, "")
	require.NoError(t, err)
	require.Equal(t, "pinned", view.Answers[0].Status)
	require.Nil(t, view.Flags)
}

func TestDecisionSQLiteRaiseRules(t *testing.T) {
	svc, _ := realDecisionService(t, DecisionConfig{})
	ctx := context.Background()
	req := baseRequest()
	_, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-99", To: "founder", RequestKey: "k0", Request: req})
	wantCode(t, err, DecisionNotFound)

	req.Key = "hs1:gate"
	first, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "k1", Request: req})
	require.NoError(t, err)
	same, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "k2", Request: req})
	require.NoError(t, err)
	require.True(t, same.Idempotent)
	require.Equal(t, first.EventID, same.EventID, "identical content under the same key is a no-op")
	req.Question = "Merge it now?"
	second, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "k3", Request: req})
	require.NoError(t, err)
	require.NotEqual(t, first.EventID, second.EventID)
	old, err := svc.Show(ctx, first.EventID, "founder")
	require.NoError(t, err)
	require.Equal(t, DecisionSuperseded, old.Card.State, "a re-ask supersedes the current request")
	_, err = svc.Answer(ctx, AnswerRequest{Ref: first.EventID, Author: "founder", RequestKey: "a1", Answer: okAnswer("approve")})
	wantCode(t, err, DecisionSupersededCode)
}

func TestDecisionSQLiteRateLimitAndList(t *testing.T) {
	limit := 0
	svc, _ := realDecisionService(t, DecisionConfig{RaisePerHour: func() int { return limit }})
	ctx := context.Background()
	raiseReal(t, svc, "k1", "one")
	raiseReal(t, svc, "k2", "two")
	limit = 2
	_, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "k3", Request: baseRequest()})
	wantCode(t, err, DecisionRateLimited)
	page, err := svc.List(ctx, "founder", DecisionFilter{Addressee: "founder", Limit: 1})
	require.NoError(t, err)
	require.Len(t, page.Views, 1)
	require.NotEmpty(t, page.Next)
	rest, err := svc.List(ctx, "founder", DecisionFilter{Addressee: "founder", Limit: 1, Cursor: page.Next})
	require.NoError(t, err)
	require.Len(t, rest.Views, 1)
	require.NotEqual(t, page.Views[0].ID, rest.Views[0].ID)
	none, err := svc.List(ctx, "founder", DecisionFilter{Addressee: "nobody"})
	require.NoError(t, err)
	require.Empty(t, none.Views)
}

func TestDecisionSQLiteAcksAndFlags(t *testing.T) {
	svc, _ := realDecisionService(t, DecisionConfig{})
	ctx := context.Background()
	id := raiseReal(t, svc, "k1", "Merge it?").EventID
	require.NoError(t, svc.SetAside(ctx, id, "founder"))
	view, err := svc.Show(ctx, id, "founder")
	require.NoError(t, err)
	require.True(t, view.Flags.SetAside)
	require.False(t, view.Flags.TicketMissing)
	wd, err := svc.Withdraw(ctx, WithdrawRequest{Ref: id, Author: "agent-a", RequestKey: "w1", Withdraw: model.DecisionWithdraw{ReasonCode: "moot"}})
	require.NoError(t, err)
	require.Equal(t, DecisionWithdrawn, wd.State)
	require.NoError(t, svc.AckClosed(ctx, id, "founder"))
	view, err = svc.Show(ctx, id, "founder")
	require.NoError(t, err)
	require.False(t, view.Flags.ClosedWithoutYourAnswer)
	_, err = svc.Show(ctx, "d-00000000", "founder")
	wantCode(t, err, DecisionNotFound)
}
