// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import "slices"

// Values of DecisionClosedBy.Status.
const (
	decisionCloserKnown   = "known"
	decisionCloserUnknown = "unknown"
)

// DecisionClosedBy says who closed a card, as declared (ADR-008 section 5.5,
// MTIX-219.23). It is display data: the fold never reads it. Author is the
// envelope author of the closing events, or nil when the journal does not name
// one author with certainty. On an applied card that is the asker who recorded
// the outcome; the pinned answer has its own author. EventIDs is the sorted set
// of the canonical closing events, not an order in time.
type DecisionClosedBy struct {
	How      string   `json:"how"`
	Status   string   `json:"status"`
	Author   *string  `json:"author"`
	EventIDs []string `json:"event_ids"`
}

// closedBy returns nil for a card that is not closed. The final state decides
// which events count: an applied card can also carry superseded_by, and a
// deleted ticket overrides an outcome.
func (l loaded) closedBy() *DecisionClosedBy {
	switch l.card.State {
	case DecisionApplied, DecisionWithdrawn:
		ids := l.closingReplies()
		return newDecisionClosedBy(string(l.card.State), ids, repeated(l.asker(), len(ids)))
	case DecisionSuperseded:
		// Rule 4 accepts a replacement by the same author only.
		ids := l.card.SupersededBy
		return newDecisionClosedBy(string(l.card.State), ids, repeated(l.asker(), len(ids)))
	case DecisionInvalid:
		if l.card.InvalidReason != "ticket_deleted" {
			return newDecisionClosedBy(l.card.InvalidReason, nil, nil)
		}
		matched, _ := matchingTicketDeletes(l.req.Payload.Ticket, l.rec.Deletes)
		ids, authors := make([]string, 0, len(matched)), make([]string, 0, len(matched))
		for _, d := range matched {
			ids, authors = append(ids, d.EventID), append(authors, d.Author)
		}
		return newDecisionClosedBy(l.card.InvalidReason, ids, authors)
	default:
		return nil
	}
}

// closingReplies lists the asker's canonical events that put the card in its
// state: every withdraw, or every applied outcome that names the pinned answer.
func (l loaded) closingReplies() []string {
	set := canonicalDecisions(l.rec.Events)
	var ids []string
	for _, e := range set.members {
		if e.Author != l.asker() || e.invalidReason() != "" || set.resolve(e.Payload.Target) != l.rec.ID {
			continue
		}
		o := e.Payload.DecisionOutcome
		applied := e.Payload.Kind == "outcome" && o != nil && o.Result == "applied" && set.resolve(o.Answer) == l.card.PinnedAnswerID
		withdrawn := e.Payload.Kind == "withdraw" && e.Payload.DecisionWithdraw != nil
		if (l.card.State == DecisionApplied && applied) || (l.card.State == DecisionWithdrawn && withdrawn) {
			ids = append(ids, e.ID)
		}
	}
	return ids
}

// newDecisionClosedBy names an author only when every closing event has an id
// and all of them have the same author. Which of two events came first differs
// between replicas, and ids are chosen by clients, so neither breaks a tie.
func newDecisionClosedBy(how string, ids, authors []string) *DecisionClosedBy {
	c := &DecisionClosedBy{How: how, Status: decisionCloserUnknown, EventIDs: []string{}}
	certain := len(ids) > 0
	for i, id := range ids {
		if id == "" {
			certain = false
			continue
		}
		certain = certain && authors[i] != "" && authors[i] == authors[0]
		c.EventIDs = append(c.EventIDs, id)
	}
	slices.Sort(c.EventIDs)
	c.EventIDs = slices.Compact(c.EventIDs)
	if certain {
		author := authors[0]
		c.Status, c.Author = decisionCloserKnown, &author
	}
	return c
}

func repeated(author string, n int) []string { return slices.Repeat([]string{author}, n) }
