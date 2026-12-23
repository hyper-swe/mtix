// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/hyper-swe/mtix/internal/model"
)

// RaiseRequest is the input of DecisionService.Raise. Request.Ticket is
// ignored: mtix fills it from the journal (A12), never the caller.
type RaiseRequest struct {
	Author, TicketID, To, RequestKey string
	Request                          model.DecisionRequest
	RequiresOutcome                  *bool // nil means true (ADR-008 OQ-14)
}

// AnswerRequest is the input of DecisionService.Answer.
type AnswerRequest struct {
	OnlyOpen                bool          `json:"-"` // local interactive walk only
	Confirmed               *DecisionView // optional prompt snapshot, never part of the wire payload
	Ref, Author, RequestKey string
	Answer                  model.DecisionAnswer
	// OwnAnswer says that an answer without an option is meant: words instead
	// of a listed option (MTIX-219.76). Never part of the wire payload.
	OwnAnswer bool
}

// OutcomeRequest is the input of DecisionService.Outcome. ResolveConflict
// names the chosen answer when applying a CONFLICTED card; the outcome's
// Answer field records that choice (no wire change, lead ruling DQ3).
type OutcomeRequest struct {
	Ref, Author, RequestKey, Answer, Result string
	SeenAnswers                             []string
	Receipt                                 *model.DecisionReceipt
	Refusal                                 *model.DecisionRefusal
	ResolveConflict                         string
}

// WithdrawRequest is the input of DecisionService.Withdraw.
type WithdrawRequest struct {
	Ref, Author, RequestKey string
	Withdraw                model.DecisionWithdraw
}

// loaded is one request with its fold result.
type loaded struct {
	rec  DecisionRecord
	req  *DecisionFoldEvent
	card DecisionFoldCard
	// fence is set by loadForWrite: the position its write checks (MTIX-219.46).
	fence DecisionFence
}

func requireDecisionIdentity(author string) error {
	if author == "" || author == "cli" {
		return decisionFail(DecisionIdentityRequired, "set MTIX_AUTHOR_ID or run: mtix config set author_id <id>", "author %q is not an identity", author)
	}
	return nil
}

func foldRecord(rec DecisionRecord) (*DecisionFoldEvent, DecisionFoldCard) {
	// The fold sees the whole scope so cycles and same-key requests resolve as
	// over the full journal (MTIX-219.41); only the request's card is returned.
	cards := FoldDecisions(append(rec.Events[:len(rec.Events):len(rec.Events)], rec.Scope...), rec.Deletes)
	for i := range rec.Events {
		if rec.Events[i].ID == rec.ID {
			return &rec.Events[i], cards[rec.ID]
		}
	}
	return nil, DecisionFoldCard{}
}

func (s *DecisionService) loadByID(ctx context.Context, id string) (loaded, error) {
	rec, err := s.store.LoadDecision(ctx, id)
	if err != nil {
		return loaded{}, mapDecisionStoreErr(err, "decision")
	}
	req, card := foldRecord(rec)
	if req == nil {
		return loaded{}, decisionFail(DecisionNotFound, "", "decision not found")
	}
	return loaded{rec: rec, req: req, card: card}, nil
}

// loadForWrite is load after catchUp, for answer, outcome, withdraw and acks.
// The card carries the fence its write checks (MTIX-219.46): any decision
// event by author, by the card's asker or on this card since the lookups makes
// the write redo them. The asker is fenced because a re-ask that supersedes
// the card is a new request by the asker, not an event on this card.
func (s *DecisionService) loadForWrite(ctx context.Context, ref, author string) (loaded, error) {
	fence, err := s.catchUp(ctx)
	if err != nil {
		return loaded{}, err
	}
	l, err := s.load(ctx, ref)
	if err != nil {
		return loaded{}, err
	}
	fence.Authors, fence.Watch = []string{author, l.asker()}, []string{l.rec.ID}
	l.fence = fence
	return l, nil
}

func (s *DecisionService) load(ctx context.Context, ref string) (loaded, error) {
	id, err := s.store.ResolveDecision(ctx, ref)
	if err != nil {
		return loaded{}, mapDecisionStoreErr(err, "decision")
	}
	return s.loadByID(ctx, id)
}

// closedCode maps an unusable card to its section 9.1 code ("" when usable).
func (l loaded) closedCode() DecisionCode {
	switch {
	case l.card.State == DecisionInvalid && l.card.InvalidReason == "ticket_deleted":
		return DecisionTicketDeletedCode
	case l.card.State == DecisionInvalid:
		return DecisionUnsupported
	case l.card.State == DecisionWithdrawn:
		return DecisionWithdrawnCode
	case l.card.State == DecisionSuperseded:
		return DecisionSupersededCode
	}
	return ""
}

func (l loaded) closedErr() error {
	if c := l.closedCode(); c != "" {
		return decisionFail(c, "", "decision %s is %s", DecisionShortID(l.rec.ID), strings.ToLower(string(l.card.State)))
	}
	return nil
}

// retried returns the first result of a mutation repeated under the same key.
func (s *DecisionService) retried(ctx context.Context, author, key, kind string, l loaded) (*DecisionResult, error) {
	if key == "" {
		return nil, decisionFail(DecisionInvalidInput, "", "request_key is required")
	}
	hits, err := s.store.FindDecisionByKey(ctx, author, key)
	if err != nil {
		return nil, fmt.Errorf("look up request key: %w", err)
	}
	if len(hits) == 0 {
		return nil, nil //nolint:nilnil // no earlier write under this key
	}
	h := hits[0]
	if h.Kind != kind {
		// A key names one mutation kind. Writing under it would land the card in
		// duplicate_key_conflict, so the second use is refused (ADR-008 section 4.5).
		return nil, decisionFail(DecisionInvalidInput, "use a new request_key", "request_key %q was already used for a %s", key, h.Kind)
	}
	if h.DecisionID != l.rec.ID {
		// A key names one mutation of one card. Replaying another card's
		// result would drop this write without a trace.
		return nil, decisionFail(DecisionInvalidInput, "use a new request_key", "request_key %q was already used for another decision", key)
	}
	return &DecisionResult{EventID: h.EventID, DecisionID: l.rec.ID, State: l.card.State, Idempotent: true}, nil
}

// IsAnswerRetry reports whether author already answered the card id under key.
// A key used for another card or another kind of write is refused, as it would
// be by Answer.
func (s *DecisionService) IsAnswerRetry(ctx context.Context, id, author, key string) (bool, error) {
	l, err := s.loadByID(ctx, id)
	if err != nil {
		return false, err
	}
	prior, err := s.retried(ctx, author, key, "answer", l)
	return prior != nil, err
}

// validAnswers is V of ADR-008 section 3.4: every eligible answer, refused or not.
func (l loaded) validAnswers() map[string]decisionAnswerValue {
	out := make(map[string]decisionAnswerValue)
	for i := range l.rec.Events {
		e := &l.rec.Events[i]
		if e.Payload.Kind != "answer" || e.Payload.DecisionAnswer == nil || e.Payload.Target != l.rec.ID || e.DecodeErr != nil {
			continue
		}
		if v, ok := eligibleAnswerValue(l.req, e); ok {
			out[e.ID] = v
		}
	}
	return out
}

func (l loaded) asker() string { return l.req.Author }

func (s *DecisionService) write(ctx context.Context, l loaded, w DecisionWrite, kind string) (DecisionResult, error) {
	w.At = s.cfg.Now()
	w.Target = l.rec.ID
	w.Hop = s.hop(w.To)
	w.Fence = &l.fence
	s.readyToWrite()
	res, err := s.store.WriteDecision(ctx, w)
	if err != nil {
		return DecisionResult{}, mapDecisionStoreErr(err, kind)
	}
	result, err := s.result(ctx, l.rec.ID, res)
	if err != nil && kind == "answer" {
		// The store has already committed. Do not retry the write or map
		// a subsequent read error to an answer refusal.
		return DecisionResult{EventID: res.EventID, DecisionID: l.rec.ID,
			Idempotent: res.Existing, CardUnavailable: true}, nil
	}
	return result, err
}

func (s *DecisionService) result(ctx context.Context, id string, res DecisionWriteResult) (DecisionResult, error) {
	l, err := s.loadByID(ctx, id)
	if err != nil {
		return DecisionResult{}, err
	}
	return DecisionResult{EventID: res.EventID, DecisionID: id, State: l.card.State, Idempotent: res.Existing}, nil
}

func fixedPayload(h model.DecisionHeader, target string, p model.DecisionPayload, author string) ([]byte, error) {
	p.DecisionHeader, p.Target = h, target
	raw, err := marshalDecision(p)
	if err != nil {
		return nil, err
	}
	if _, err := model.DecodeDecision(raw, author, true); err != nil {
		return nil, decisionFail(DecisionInvalidInput, "", "invalid decision: %v", err)
	}
	return raw, nil
}

func marshalDecision(p model.DecisionPayload) ([]byte, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("marshal decision: %w", err)
	}
	return raw, nil
}

func stringIn(s string, list []string) bool { return slices.Contains(list, s) }
