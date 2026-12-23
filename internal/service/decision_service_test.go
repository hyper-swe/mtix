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

func wantCode(t *testing.T, err error, code DecisionCode) {
	t.Helper()
	require.Error(t, err)
	require.Equal(t, code, DecisionErrorCode(err), err.Error())
}

func ans(svc *DecisionService, ref, author, key string, a model.DecisionAnswer) (DecisionResult, error) {
	return svc.Answer(context.Background(), AnswerRequest{Ref: ref, Author: author, RequestKey: key, Answer: a})
}

func TestDecisionRaiseFillsTicketAndWrites(t *testing.T) {
	svc, st := newTestDecisionService(t)
	req := baseRequest()
	req.Ticket = model.DecisionTicket{UID: "forged"}
	res, err := svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: "k1", Request: req})
	require.NoError(t, err)
	require.Len(t, st.events, 1)
	got := st.events[0].Payload
	require.Equal(t, "uid-T-1", got.Ticket.UID, "ticket filled by mtix, never the caller")
	require.True(t, got.RequiresOutcome, "requires_outcome defaults true")
	require.Equal(t, int64(4), st.writes[0].Hop)
	require.Equal(t, "founder", st.writes[0].To)
	require.Equal(t, res.EventID, st.events[0].ID)
	require.Equal(t, DecisionOpen, res.State)
}

func TestDecisionRaiseLinkPolicy(t *testing.T) {
	svc, _ := newTestDecisionService(t)
	req := baseRequest()
	req.Links = nil
	req.Category = "gate-2"
	_, err := svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: "k1", Request: req})
	wantCode(t, err, DecisionLinkRequired)
}

func TestDecisionRaiseIdentityRequired(t *testing.T) {
	svc, _ := newTestDecisionService(t)
	for _, a := range []string{"cli", ""} {
		_, err := svc.Raise(context.Background(), RaiseRequest{Author: a, TicketID: "T-1", To: "founder", RequestKey: "k1", Request: baseRequest()})
		wantCode(t, err, DecisionIdentityRequired)
	}
	_, err := ans(svc, "x", "cli", "k", okAnswer("approve"))
	wantCode(t, err, DecisionIdentityRequired)
}

func TestDecisionRaiseReaskSupersedesAndIdentityNoop(t *testing.T) {
	svc, st := newTestDecisionService(t)
	ctx := context.Background()
	req := baseRequest()
	req.Key = "hs1:r1:gate2"
	first, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: "k1", Request: req})
	require.NoError(t, err)
	// identical content under a new request_key: a no-op returning the existing id
	again, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: "k2", Request: req})
	require.NoError(t, err)
	require.Equal(t, first.EventID, again.EventID)
	require.True(t, again.Idempotent)
	require.Len(t, st.events, 1)
	// different content: a new request superseding the current one
	req.Question = "Merge it now?"
	third, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: "k3", Request: req})
	require.NoError(t, err)
	require.NotEqual(t, first.EventID, third.EventID)
	require.Equal(t, []string{first.EventID}, st.events[1].Payload.Supersedes)
}

func TestDecisionRaiseRetryKeyReturnsFirstResult(t *testing.T) {
	svc, st := newTestDecisionService(t)
	ctx := context.Background()
	r := RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: "k1", Request: baseRequest()}
	first, err := svc.Raise(ctx, r)
	require.NoError(t, err)
	retry, err := svc.Raise(ctx, r)
	require.NoError(t, err)
	require.Equal(t, first.EventID, retry.EventID)
	require.True(t, retry.Idempotent)
	require.Len(t, st.events, 1)
	r.Request.Question = "different"
	_, err = svc.Raise(ctx, r)
	wantCode(t, err, DecisionInvalidInput)
}

func TestDecisionRaiseRateLimit(t *testing.T) {
	ctx := context.Background()
	raise := func(svc *DecisionService, key string) error {
		req := baseRequest()
		req.Question = "q " + key
		_, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: key, Request: req})
		return err
	}
	unset, _ := newTestDecisionService(t)
	for _, k := range []string{"a", "b", "c"} {
		require.NoError(t, raise(unset, k), "unset means no limit")
	}
	st := &fakeDecisionStore{}
	limited, err := NewDecisionService(st, DecisionConfig{Now: func() time.Time { return testNow }, RaisePerHour: func() int { return 2 }})
	require.NoError(t, err)
	require.NoError(t, raise(limited, "a"))
	require.NoError(t, raise(limited, "b"))
	wantCode(t, raise(limited, "c"), DecisionRateLimited)
	require.NoError(t, raise(limited, "a"), "a retry never counts")
}

func TestDecisionRaiseInvalidAndDeleted(t *testing.T) {
	svc, _ := newTestDecisionService(t)
	req := baseRequest()
	req.Question = ""
	_, err := svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: "k1", Request: req})
	wantCode(t, err, DecisionInvalidInput)
	_, err = svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "T-1", RequestKey: "k1", Request: baseRequest()})
	wantCode(t, err, DecisionInvalidInput)
}

func TestDecisionAnswerWritesAndAcksInSameWrite(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	res, err := ans(svc, DecisionShortID(id), "founder", "a1", okAnswer("approve"))
	require.NoError(t, err)
	require.Equal(t, DecisionAnswered, res.State)
	w := st.writes[len(st.writes)-1]
	require.Equal(t, "agent-a", w.To, "answers are addressed to the asker")
	require.Equal(t, int64(4), w.Hop)
	require.Equal(t, "founder", w.AckAgent)
	require.Equal(t, id, w.AckEvent, "ack-on-answer rides the write transaction")
}

func TestDecisionAnswerLookupErrors(t *testing.T) {
	svc, st := newTestDecisionService(t)
	_, err := ans(svc, "d-00000000", "founder", "a1", okAnswer("approve"))
	wantCode(t, err, DecisionNotFound)
	seed(t, st, nil)
	seed(t, st, nil)
	_, err = ans(svc, "01900000-", "founder", "a1", okAnswer("approve"))
	wantCode(t, err, DecisionAmbiguousID)
}

func TestDecisionAnswerAuthority(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	_, err := ans(svc, id, "agent-a", "a1", okAnswer("approve")) // forged answer under the asker's own id
	wantCode(t, err, DecisionSelfAnswer)
	_, err = ans(svc, id, "stranger", "a2", okAnswer("approve"))
	wantCode(t, err, DecisionNotAnAnswerer)
	agent := okAnswer("approve")
	agent.Decider.Kind, agent.Channel = "agent", "mcp"
	_, err = ans(svc, id, "founder", "a3", agent)
	wantCode(t, err, DecisionUserChannel)
	spoof := okAnswer("approve")
	spoof.Channel = "mcp" // a user decider over an agent channel
	_, err = ans(svc, id, "founder", "a4", spoof)
	wantCode(t, err, DecisionUserChannel)
	front := okAnswer("approve")
	front.Channel = "frontend:acme"
	_, err = ans(svc, id, "founder", "a5", front)
	wantCode(t, err, DecisionAttestation)
	require.Len(t, st.writes, 0, "refusals write nothing")
}

func TestDecisionAnswerAgentAllowedWhenAny(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, func(r *model.DecisionRequest) { r.AnswerableBy = "any" })
	agent := okAnswer("approve")
	agent.Decider.Kind, agent.Channel = "agent", "mcp"
	_, err := ans(svc, id, "founder", "a1", agent)
	require.NoError(t, err)
}

func TestDecisionAnswerInputNoteAndLinks(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	a := okAnswer("directive")
	a.InputValue = "  "
	_, err := ans(svc, id, "founder", "a1", a)
	wantCode(t, err, DecisionInputRequired)
	a = okAnswer("amend")
	a.Note = " "
	_, err = ans(svc, id, "founder", "a2", a)
	wantCode(t, err, DecisionNoteRequired)
	a = okAnswer("approve")
	a.OpenedLinks = nil
	_, err = ans(svc, id, "founder", "a3", a)
	wantCode(t, err, DecisionLinkNotOpened)
	a = okAnswer("nonesuch")
	_, err = ans(svc, id, "founder", "a4", a)
	wantCode(t, err, DecisionInvalidInput)
}

func TestDecisionAnswerIdempotentAndConflict(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	first, err := ans(svc, id, "founder", "a1", okAnswer("approve"))
	require.NoError(t, err)
	n := len(st.events)
	dup, err := ans(svc, id, "founder", "a2", okAnswer("approve"))
	require.NoError(t, err)
	require.True(t, dup.Idempotent)
	require.Equal(t, first.EventID, dup.EventID)
	require.Len(t, st.events, n, "no event for an idempotent duplicate")
	_, err = ans(svc, id, "founder", "a3", okAnswer("amend"))
	wantCode(t, err, DecisionConflict)
	retry, err := ans(svc, id, "founder", "a1", okAnswer("approve")) // retry key
	require.NoError(t, err)
	require.Equal(t, first.EventID, retry.EventID)
}

// closedStateCase prepares a card in a state that refuses an answer.
type closedStateCase struct {
	name string
	code DecisionCode
	prep func(*testing.T, *fakeDecisionStore, string)
}

// closedStateCases lists every closed state and the code its answer returns.
func closedStateCases() []closedStateCase {
	return []closedStateCase{
		{"withdrawn", DecisionWithdrawnCode, func(t *testing.T, st *fakeDecisionStore, id string) {
			seedEvent(t, st, "agent-a", "founder", model.DecisionPayload{DecisionHeader: model.DecisionHeader{V: 1, Kind: "withdraw", RequestKey: "w"}, Target: id, DecisionWithdraw: &model.DecisionWithdraw{ReasonCode: "moot"}})
		}},
		{"applied", DecisionAppliedCode, func(t *testing.T, st *fakeDecisionStore, id string) {
			a := seedAnswer(t, st, "founder", id, "approve", "")
			seedEvent(t, st, "agent-a", "founder", model.DecisionPayload{DecisionHeader: model.DecisionHeader{V: 1, Kind: "outcome", RequestKey: "o"}, Target: id, DecisionOutcome: &model.DecisionOutcome{Answer: a, Result: "applied"}})
		}},
		{"superseded", DecisionSupersededCode, func(t *testing.T, st *fakeDecisionStore, id string) {
			r := baseRequest()
			r.Supersedes = []string{id}
			r.Ticket = model.DecisionTicket{UID: "uid-T-1", Ancestors: []string{}, Paths: []string{"T-1"}, PathMatch: []bool{true}}
			seedEvent(t, st, "agent-a", "founder", model.DecisionPayload{DecisionHeader: model.DecisionHeader{V: 1, Kind: "request", RequestKey: "n"}, DecisionRequest: &r})
		}},
		{"deleted", DecisionTicketDeletedCode, func(_ *testing.T, st *fakeDecisionStore, _ string) { st.deleted = true }},
		{"unsupported", DecisionUnsupported, func(_ *testing.T, st *fakeDecisionStore, id string) {
			for i := range st.events {
				if st.events[i].ID == id {
					st.events[i].DecodeErr = model.ErrDecisionUnsupported
				}
			}
		}},
	}
}

func TestDecisionAnswerClosedStates(t *testing.T) {
	for _, c := range closedStateCases() {
		t.Run(c.name, func(t *testing.T) {
			svc, st := newTestDecisionService(t)
			id := seed(t, st, func(r *model.DecisionRequest) { r.Supersedes = nil })
			c.prep(t, st, id)
			_, err := ans(svc, id, "founder", "zz", okAnswer("approve"))
			wantCode(t, err, c.code)
		})
	}
}

func TestDecisionOutcomeRules(t *testing.T) {
	svc, st := newTestDecisionService(t)
	ctx := context.Background()
	id := seed(t, st, nil)
	a1 := seedAnswer(t, st, "founder", id, "approve", "")
	_, err := svc.Outcome(ctx, OutcomeRequest{Ref: id, Author: "founder", RequestKey: "o1", Answer: a1, Result: "applied"}) // forged: not the asker
	wantCode(t, err, DecisionNotAsker)
	_, err = svc.Outcome(ctx, OutcomeRequest{Ref: id, Author: "cli", RequestKey: "o1", Answer: a1, Result: "applied"})
	wantCode(t, err, DecisionIdentityRequired)
	_, err = svc.Outcome(ctx, OutcomeRequest{Ref: id, Author: "agent-a", RequestKey: "o1", Answer: "missing", Result: "applied"})
	wantCode(t, err, DecisionInvalidInput)
	_, err = svc.Outcome(ctx, OutcomeRequest{Ref: id, Author: "agent-a", RequestKey: "o1", Answer: a1, Result: "refused"})
	wantCode(t, err, DecisionInvalidInput) // refusal text required
	// conflicted: applied refuses unless --resolve-conflict names the answer
	r := seed(t, st, func(r *model.DecisionRequest) { r.Answerers = []string{"b"} })
	x1 := seedAnswer(t, st, "founder", r, "approve", "")
	seedAnswer(t, st, "b", r, "amend", "n")
	_, err = svc.Outcome(ctx, OutcomeRequest{Ref: r, Author: "agent-a", RequestKey: "o2", Answer: x1, Result: "applied"})
	wantCode(t, err, DecisionConflictedCode)
	res, err := svc.Outcome(ctx, OutcomeRequest{Ref: r, Author: "agent-a", RequestKey: "o3", Answer: x1, Result: "applied", ResolveConflict: x1})
	require.NoError(t, err)
	require.Equal(t, DecisionApplied, res.State)
	w := st.writes[len(st.writes)-1]
	require.Equal(t, "founder", w.To, "outcomes are addressed to the decider")
	again, err := svc.Outcome(ctx, OutcomeRequest{Ref: r, Author: "agent-a", RequestKey: "o4", Answer: x1, Result: "applied"})
	require.NoError(t, err)
	require.True(t, again.Idempotent)
}

func TestDecisionOutcomeRefusalShape(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	a1 := seedAnswer(t, st, "founder", id, "approve", "")
	res, err := svc.Outcome(context.Background(), OutcomeRequest{Ref: id, Author: "agent-a", RequestKey: "o1", Answer: a1, Result: "refused", Refusal: &model.DecisionRefusal{Text: "not safe", Code: "unsafe"}})
	require.NoError(t, err)
	require.Equal(t, DecisionOpen, res.State, "a refusal reopens the card")
	out := st.events[len(st.events)-1].Payload
	require.Equal(t, []string{a1}, out.SeenAnswers, "seen_answers defaults to the answer")
}

func TestDecisionWithdrawRules(t *testing.T) {
	svc, st := newTestDecisionService(t)
	ctx := context.Background()
	id := seed(t, st, nil)
	_, err := svc.Withdraw(ctx, WithdrawRequest{Ref: id, Author: "founder", RequestKey: "w1", Withdraw: model.DecisionWithdraw{ReasonCode: "moot"}}) // forged
	wantCode(t, err, DecisionNotAsker)
	el := &model.DecisionElsewhere{Channel: "chat", Decider: model.DecisionActor{Kind: "user"}}
	seedAnswer(t, st, "founder", id, "approve", "")
	_, err = svc.Withdraw(ctx, WithdrawRequest{Ref: id, Author: "agent-a", RequestKey: "w2", Withdraw: model.DecisionWithdraw{ReasonCode: "answered_elsewhere", Elsewhere: el}})
	wantCode(t, err, DecisionConflict) // card is answered, not open or conflicted
	open := seed(t, st, nil)
	_, err = svc.Withdraw(ctx, WithdrawRequest{Ref: open, Author: "agent-a", RequestKey: "w3", Withdraw: model.DecisionWithdraw{ReasonCode: "answered_elsewhere"}})
	wantCode(t, err, DecisionInvalidInput) // elsewhere required
	res, err := svc.Withdraw(ctx, WithdrawRequest{Ref: open, Author: "agent-a", RequestKey: "w4", Withdraw: model.DecisionWithdraw{ReasonCode: "answered_elsewhere", Elsewhere: el}})
	require.NoError(t, err)
	require.Equal(t, DecisionWithdrawn, res.State)
	require.Equal(t, "founder", st.writes[len(st.writes)-1].To, "withdraws are addressed to the addressee")
	again, err := svc.Withdraw(ctx, WithdrawRequest{Ref: open, Author: "agent-a", RequestKey: "w5", Withdraw: model.DecisionWithdraw{ReasonCode: "moot"}})
	require.NoError(t, err)
	require.True(t, again.Idempotent)
}

func TestDecisionAcksShowList(t *testing.T) {
	svc, st := newTestDecisionService(t)
	ctx := context.Background()
	open := seed(t, st, nil)
	require.NoError(t, svc.SetAside(ctx, open, "founder"))
	require.Equal(t, "set_aside", st.acks[0].kind)
	require.Equal(t, testNow, st.acks[0].at, "injected clock")
	require.ErrorIs(t, svc.AckClosed(ctx, open, "founder"), model.ErrInvalidInput, "open card is not closed")
	require.ErrorIs(t, svc.AckAttention(ctx, open, "founder"), model.ErrInvalidInput, "no conflict flag")
	wd := seed(t, st, nil)
	seedEvent(t, st, "agent-a", "founder", model.DecisionPayload{DecisionHeader: model.DecisionHeader{V: 1, Kind: "withdraw", RequestKey: "w"}, Target: wd, DecisionWithdraw: &model.DecisionWithdraw{ReasonCode: "moot"}})
	require.NoError(t, svc.AckClosed(ctx, wd, "founder"))
	require.Equal(t, "closed", st.acks[1].kind)
	v, err := svc.Show(ctx, open, "founder")
	require.NoError(t, err)
	require.True(t, v.Flags.SetAside)
	require.Equal(t, DecisionOpen, v.Card.State)
	list, err := svc.List(ctx, "founder", DecisionFilter{Addressee: "founder"})
	require.NoError(t, err)
	require.Len(t, list.Views, 2)
}

func TestDecisionServiceNeedsClock(t *testing.T) {
	_, err := NewDecisionService(&fakeDecisionStore{}, DecisionConfig{})
	require.ErrorIs(t, err, model.ErrInvalidInput)
}

// TestDecisionAdapterErrorsMapped checks that the adapter-owned section 9.1
// codes are mapped and are not returned by the service (lead scope ruling 2026-11-24).
func TestDecisionAdapterErrorsMapped(t *testing.T) {
	for _, code := range []string{"NOT_LOOPBACK", "ORIGIN_MISMATCH", "SESSION_REQUIRED", "TOKEN_INVALID", "TOKEN_EXPIRED", "FRONTEND_TOKEN_INVALID", "NOT_ALLOWED_VIA_FRONTEND"} {
		require.NotEmpty(t, DecisionAdapterErrors[code], code)
	}
}

type replacedAnswerStore struct {
	*fakeDecisionStore
	replacement DecisionFoldEvent
	restore     bool
	reads       int
}

func (s *replacedAnswerStore) LoadDecision(ctx context.Context, id string) (DecisionRecord, error) {
	s.reads++
	return s.fakeDecisionStore.LoadDecision(ctx, id)
}

func (s *replacedAnswerStore) FindDecisionByKey(ctx context.Context, author, key string) ([]DecisionKeyHit, error) {
	previous := s.events[1]
	s.events[1] = s.replacement
	hits, err := s.fakeDecisionStore.FindDecisionByKey(ctx, author, key)
	if s.restore {
		s.events[1] = previous
	}
	return hits, err
}

func TestDecisionAnswerReplayRechecksKey(t *testing.T) {
	for _, restore := range []bool{false, true} {
		svc, st := newTestDecisionService(t)
		id := seed(t, st, nil)
		event := seedAnswer(t, st, "founder", id, "approve", "old")
		st.override = event
		seedAnswer(t, st, "founder", id, "approve", "new")
		store := &replacedAnswerStore{fakeDecisionStore: st, replacement: st.events[2], restore: restore}
		st.events = st.events[:2]
		svc.store = store
		result, err := ans(svc, id, "founder", store.replacement.Payload.RequestKey, okAnswer("approve"))
		require.Empty(t, st.writes)
		require.Equal(t, 2, store.reads)
		if restore {
			require.Error(t, err)
			require.Nil(t, result.Repeat)
			continue
		}
		require.NoError(t, err)
		require.NotNil(t, result.Repeat)
		require.Equal(t, event, result.Repeat.Event.ID)
		require.Equal(t, store.replacement.Payload.RequestKey, result.Repeat.Event.Payload.RequestKey)
		require.Equal(t, "new", result.Repeat.Event.Payload.Note)
	}
}

type failCommittedRead struct {
	DecisionStore
	next bool
}

func (s *failCommittedRead) WriteDecision(ctx context.Context, w DecisionWrite) (DecisionWriteResult, error) {
	r, err := s.DecisionStore.WriteDecision(ctx, w)
	s.next = err == nil
	return r, err
}

func (s *failCommittedRead) LoadDecision(ctx context.Context, id string) (DecisionRecord, error) {
	if s.next {
		s.next = false
		return DecisionRecord{}, context.Canceled
	}
	return s.DecisionStore.LoadDecision(ctx, id)
}

func TestDecisionAnswerRetainsReceiptAfterReadFailure(t *testing.T) {
	svc, store := newTestDecisionService(t)
	id := seed(t, store, nil)
	svc.store = &failCommittedRead{DecisionStore: store}
	result, err := ans(svc, id, "founder", "one", okAnswer("approve"))
	require.NoError(t, err)
	require.Equal(t, id, result.DecisionID)
	require.NotEmpty(t, result.EventID)
	require.Empty(t, result.State)
	require.True(t, result.CardUnavailable)
	require.False(t, result.Idempotent)
	again, err := ans(svc, id, "founder", "one", okAnswer("approve"))
	require.NoError(t, err)
	require.True(t, again.Idempotent)
	require.Equal(t, result.EventID, again.EventID)
	require.Len(t, store.events, 2)
}

func TestDecisionRaise_RefusesExplicitSupersedesBeforeReplay(t *testing.T) {
	svc, st := newTestDecisionService(t)
	r := RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: "first", Request: baseRequest()}
	first, err := svc.Raise(t.Context(), r)
	require.NoError(t, err)
	for _, key := range []string{"first", "fresh"} {
		for _, ids := range [][]string{{}, {first.EventID}} {
			r.RequestKey = key
			r.Request.Supersedes = ids
			_, err = svc.Raise(t.Context(), r)
			wantCode(t, err, DecisionInvalidInput)
			require.ErrorContains(t, err, "Omit supersedes")
			require.ErrorContains(t, err, "same decision key")
			require.Len(t, st.events, 1)
		}
	}
}

func TestDecisionRaise_DerivesReplacementForCurrentStates(t *testing.T) {
	for _, state := range []DecisionState{DecisionOpen, DecisionAnswered, DecisionConflicted} {
		t.Run(string(state), func(t *testing.T) {
			svc, st := newTestDecisionService(t)
			r := RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: "first", Request: baseRequest()}
			r.Request.Key = "release"
			first, err := svc.Raise(t.Context(), r)
			require.NoError(t, err)
			if state != DecisionOpen {
				seedAnswer(t, st, "founder", first.EventID, "approve", "")
			}
			if state == DecisionConflicted {
				seedAnswer(t, st, "founder", first.EventID, "amend", "revise")
			}
			require.Equal(t, state, FoldDecisions(st.events, nil)[first.EventID].State)
			r.RequestKey = "second"
			r.Request.Question = "Proceed after revision?"
			_, err = svc.Raise(t.Context(), r)
			require.NoError(t, err)
			require.Equal(t, []string{first.EventID}, st.events[len(st.events)-1].Payload.Supersedes)
		})
	}
}
