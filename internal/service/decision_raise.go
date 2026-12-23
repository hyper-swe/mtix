// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
)

// current is an open-ish request that a re-ask with the same key replaces.
type currentRequest struct{ id, identity string }

// DecisionSupersedesHint explains how to replace a request without supplying IDs.
const DecisionSupersedesHint = "Omit supersedes. To re-ask a question, use the same decision key with changed content and a new request_key."

// Raise writes a request (ADR-008 sections 3.2, 4.6): it fills the ticket from
// the journal, enforces the link policy and the raise rate, turns a re-ask
// into a supersede and an identical raise into a no-op.
func (s *DecisionService) Raise(ctx context.Context, r RaiseRequest) (DecisionResult, error) {
	if err := requireDecisionIdentity(r.Author); err != nil {
		return DecisionResult{}, err
	}
	if r.Request.Supersedes != nil {
		return DecisionResult{}, decisionFail(DecisionInvalidInput, "", DecisionSupersedesHint)
	}
	if r.To == "" || r.TicketID == "" || r.RequestKey == "" {
		return DecisionResult{}, decisionFail(DecisionInvalidInput, "", "to, ticket and request_key are required")
	}
	if missing := MissingDecisionLink(&r.Request, s.cfg.RequiredLinkKind, s.cfg.RequireLink); missing != "" {
		return DecisionResult{}, decisionFail(DecisionLinkRequired, "add --link", "category %q requires a link of kind %q", r.Request.Category, missing)
	}
	// A concurrent raise by the same author redoes every lookup (MTIX-219.46).
	return s.fenced(fmt.Sprintf("request key %q", r.RequestKey), func() (DecisionResult, error) { return s.raiseOnce(ctx, r) })
}

func (s *DecisionService) raiseOnce(ctx context.Context, r RaiseRequest) (DecisionResult, error) {
	// A raise is a write: bring the index up to date first (install it on a
	// board that never had one, MTIX-219.43; index journal rows past the scan
	// watermark, MTIX-219.45), so the key, current-request and rate lookups
	// below see every decision already in the journal. Reads alone never do this.
	fence, err := s.catchUp(ctx)
	if err != nil {
		return DecisionResult{}, err
	}
	hits, err := s.store.FindDecisionByKey(ctx, r.Author, r.RequestKey)
	if err != nil {
		return DecisionResult{}, fmt.Errorf("look up request key: %w", err)
	}
	cur, err := s.currentByKey(ctx, r)
	if err != nil {
		return DecisionResult{}, err
	}
	stored, err := s.storedIdentity(ctx, hits)
	if err != nil {
		return DecisionResult{}, err
	}
	err = s.checkRaiseRate(ctx, r.Author, len(hits) > 0)
	if err != nil {
		return DecisionResult{}, err
	}
	// The write refuses if this author wrote a decision, or a current request
	// changed, after the lookups above (MTIX-219.46).
	fence.Authors = []string{r.Author}
	for _, c := range cur {
		fence.Watch = append(fence.Watch, c.id)
	}
	w := DecisionWrite{TicketID: r.TicketID, Author: r.Author, To: r.To, Hop: s.hop(r.To), At: s.cfg.Now(), Build: raiseBuilder(r, hits, stored, cur), Fence: &fence}
	s.readyToWrite()
	res, err := s.store.WriteDecision(ctx, w)
	if err != nil {
		return DecisionResult{}, mapDecisionStoreErr(err, "decision")
	}
	out, err := s.result(ctx, res.EventID, res)
	if err == nil && !out.Idempotent {
		out.Background = decisionBackgroundGap(&r.Request)
	}
	return out, err
}

// checkRaiseRate applies decisions.raise_per_hour (unset = no limit). A retry
// of an earlier raise never counts.
func (s *DecisionService) checkRaiseRate(ctx context.Context, author string, retry bool) error {
	if s.cfg.RaisePerHour == nil || retry {
		return nil
	}
	limit := s.cfg.RaisePerHour()
	if limit <= 0 {
		return nil
	}
	n, err := s.store.CountDecisionsRaised(ctx, author, s.cfg.Now().Add(-time.Hour))
	if err != nil {
		return fmt.Errorf("count raised decisions: %w", err)
	}
	if n >= limit {
		return decisionFail(DecisionRateLimited, "wait, or raise decisions.raise_per_hour", "%d decisions raised in the last hour (limit %d)", n, limit)
	}
	return nil
}

// currentByKey loads the live requests of (asker, key); a keyless raise has none.
func (s *DecisionService) currentByKey(ctx context.Context, r RaiseRequest) ([]currentRequest, error) {
	if r.Request.Key == "" {
		return nil, nil
	}
	ids, err := s.store.DecisionsByKey(ctx, r.Author, r.Request.Key)
	if err != nil {
		return nil, fmt.Errorf("look up decision key: %w", err)
	}
	var out []currentRequest
	for _, id := range ids {
		l, err := s.loadByID(ctx, id)
		if err != nil {
			return nil, err
		}
		if st := l.card.State; st == DecisionOpen || st == DecisionAnswered || st == DecisionConflicted {
			out = append(out, currentRequest{id: id, identity: l.req.IdentitySHA256})
		}
	}
	slices.SortFunc(out, func(a, b currentRequest) int { return compareStrings(a.id, b.id) })
	return out, nil
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// raiseBuilder runs inside the write transaction. It must not call the store.
func raiseBuilder(r RaiseRequest, hits []DecisionKeyHit, stored string, cur []currentRequest) func(DecisionBuild) (DecisionBuilt, error) {
	return func(b DecisionBuild) (DecisionBuilt, error) {
		if err := refuseDeletedTicket(r.TicketID, b); err != nil {
			return DecisionBuilt{}, err
		}
		p, req := raiseRequestPayload(r, b)
		raw, d, err := encodeDecision(p, r.Author)
		if err != nil {
			return DecisionBuilt{}, err
		}
		// A retry belongs to its original request, even after a re-ask.
		replay, err := replayedRequest(hits, stored, d.IdentitySHA256, r.RequestKey)
		if err != nil {
			return DecisionBuilt{}, err
		}
		if replay != "" {
			return DecisionBuilt{Existing: replay}, nil
		}
		if id := identicalCurrent(cur, d.IdentitySHA256); id != "" {
			return DecisionBuilt{Existing: id}, nil
		}
		if len(cur) > 0 {
			req.Supersedes = supersedeIDs(cur)
			if raw, _, err = encodeDecision(p, r.Author); err != nil {
				return DecisionBuilt{}, err
			}
		}
		body, err := model.DecisionFallback(DecisionShortID(b.EventID), r.TicketID, r.Author, req.Question)
		if err != nil {
			return DecisionBuilt{}, decisionFail(DecisionInvalidInput, "", "fallback body: %v", err)
		}
		return DecisionBuilt{Payload: raw, Body: body}, nil
	}
}

// raiseRequestPayload copies the caller's request, fills the ticket from the
// write snapshot and returns the payload with a pointer to that copy.
func raiseRequestPayload(r RaiseRequest, b DecisionBuild) (model.DecisionPayload, *model.DecisionRequest) {
	req := r.Request
	req.Ticket = b.Ticket
	req.RequiresOutcome = r.RequiresOutcome == nil || *r.RequiresOutcome
	if req.Asker.Kind == "" {
		req.Asker.Kind = "agent"
	}
	p := model.DecisionPayload{DecisionHeader: model.DecisionHeader{V: 1, Kind: "request", RequestKey: r.RequestKey}, DecisionRequest: &req}
	return p, &req
}

// identicalCurrent returns the live request whose identity equals sha, or "".
func identicalCurrent(cur []currentRequest, sha string) string {
	for _, c := range cur {
		if c.identity == sha {
			return c.id
		}
	}
	return ""
}

// storedIdentity returns the identity hash of the request stored under the key
// ("" when the key holds no request), read before the write transaction opens.
func (s *DecisionService) storedIdentity(ctx context.Context, hits []DecisionKeyHit) (string, error) {
	if len(hits) == 0 || hits[0].Kind != "request" {
		return "", nil
	}
	l, err := s.loadByID(ctx, hits[0].DecisionID)
	if err != nil {
		return "", err
	}
	return l.req.IdentitySHA256, nil
}

// replayedRequest returns the event of an earlier request under the same key
// when its content is identical, "" when there is none, and INVALID_INPUT when
// the key was used for different content.
func replayedRequest(hits []DecisionKeyHit, stored, identity, key string) (string, error) {
	if len(hits) == 0 {
		return "", nil
	}
	h := hits[0]
	if h.Kind != "request" {
		return "", decisionFail(DecisionInvalidInput, "use a new request_key", "request_key %q was already used for a %s", key, h.Kind)
	}
	if stored == "" || stored != identity {
		return "", decisionFail(DecisionInvalidInput, "use a new request_key", "request_key %q was used for different content", key)
	}
	return h.EventID, nil
}

// refuseDeletedTicket applies the ADR-008 section 3.5 predicate to the snapshot
// the store derived in the write transaction: a raise is refused while a held
// delete names the ticket or a cascading ancestor.
func refuseDeletedTicket(ticketID string, b DecisionBuild) error {
	if deleted, _ := DecisionTicketDeleted(b.Ticket, b.Deletes); deleted {
		return decisionFail(DecisionTicketDeletedCode, "raise on a live ticket", "ticket %s is deleted", ticketID)
	}
	return nil
}

func supersedeIDs(cur []currentRequest) []string {
	ids := make([]string, 0, len(cur))
	for _, c := range cur {
		ids = append(ids, c.id)
	}
	if len(ids) > 4 {
		ids = ids[len(ids)-4:]
	}
	return ids
}

func encodeDecision(p model.DecisionPayload, author string) ([]byte, model.DecodedDecision, error) {
	raw, err := marshalDecision(p)
	if err != nil {
		return nil, model.DecodedDecision{}, err
	}
	d, err := model.DecodeDecision(raw, author, true)
	if err != nil {
		return nil, d, decisionFail(DecisionInvalidInput, "", "invalid decision: %v", err)
	}
	return raw, d, nil
}
