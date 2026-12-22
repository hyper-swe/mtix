// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"slices"

	"github.com/hyper-swe/mtix/internal/model"
)

// DecisionClosing holds the members of a card that the asker's later events
// give it (ADR-008 section 9.2).
type DecisionClosing struct {
	OutcomeEvent *DecisionFoldEvent
	Outcome      *model.DecisionOutcome
	Withdrawn    *model.DecisionWithdraw
	SupersededBy []string
}

// Closing reads the outcome, the withdrawal and the superseding requests from
// the card's events, which are in journal order. Like the fold, it skips
// redacted, unsupported and malformed events and treats repeats as one event.
func (v DecisionView) Closing() DecisionClosing {
	c := DecisionClosing{SupersededBy: slices.Clone(v.Card.SupersededBy)}
	set := canonicalDecisions(v.Events)
	var counted []*DecisionFoldEvent
	for i := range v.Events {
		e := &v.Events[i]
		if e.Author == v.Asker && e.invalidReason() == "" {
			counted = append(counted, e)
		}
	}
	c.OutcomeEvent = v.shownOutcome(set, counted)
	if c.OutcomeEvent != nil {
		c.Outcome = c.OutcomeEvent.Payload.DecisionOutcome
	}
	for _, e := range counted {
		if e.Payload.Kind == "withdraw" && e.Payload.DecisionWithdraw != nil {
			c.Withdrawn = e.Payload.DecisionWithdraw
		}
	}
	return c
}

// shownOutcome picks one outcome. The fold pins the smallest id among the
// answers with an applied outcome, so a later outcome, for example one that
// arrives by sync, can move the pin. While an answer is pinned, the card shows
// the first applied outcome that names it or a repeat of it, and never the
// outcome of another answer. Without a pin it shows the latest outcome.
func (v DecisionView) shownOutcome(set decisionSet, counted []*DecisionFoldEvent) *DecisionFoldEvent {
	var latest *DecisionFoldEvent
	for _, e := range counted {
		o := e.Payload.DecisionOutcome
		if e.Payload.Kind != "outcome" || o == nil {
			continue
		}
		if v.Card.PinnedAnswerID == "" {
			latest = e
			continue
		}
		if o.Result == "applied" && set.resolve(o.Answer) == v.Card.PinnedAnswerID {
			return e
		}
	}
	return latest
}
