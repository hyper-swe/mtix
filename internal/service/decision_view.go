// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"fmt"
)

// AckClosed acknowledges a closed card for the viewer (local, kind closed).
func (s *DecisionService) AckClosed(ctx context.Context, ref, viewer string) error {
	return s.ack(ctx, ref, viewer, "closed", func(l loaded) bool {
		switch l.card.State {
		case DecisionWithdrawn, DecisionSuperseded, DecisionApplied, DecisionInvalid:
			return true
		}
		return false
	}, "is not closed")
}

// AckAttention acknowledges a needs-attention card (local, kind attention).
func (s *DecisionService) AckAttention(ctx context.Context, ref, viewer string) error {
	return s.ack(ctx, ref, viewer, "attention", func(l loaded) bool {
		return l.card.OutcomeConflict || l.card.DuplicateKeyConflict || s.needsUser(l)
	}, "does not need attention")
}

// SetAside moves an open, answered or conflicted card to the viewer's
// set-aside section (local, presentation only).
func (s *DecisionService) SetAside(ctx context.Context, ref, viewer string) error {
	return s.ack(ctx, ref, viewer, "set_aside", func(l loaded) bool {
		switch l.card.State {
		case DecisionOpen, DecisionAnswered, DecisionConflicted:
			return true
		}
		return false
	}, "cannot be set aside in this state")
}

func (s *DecisionService) ack(ctx context.Context, ref, viewer, kind string, ok func(loaded) bool, why string) error {
	if err := requireDecisionIdentity(viewer); err != nil {
		return err
	}
	_, err := s.fenced("decision "+ref, func() (DecisionResult, error) {
		l, err := s.loadForWrite(ctx, ref, viewer)
		if err != nil {
			return DecisionResult{}, err
		}
		if !ok(l) {
			return DecisionResult{}, decisionFail(DecisionInvalidInput, "", "decision %s %s", DecisionShortID(l.rec.ID), why)
		}
		s.readyToWrite()
		if err := s.store.RecordDecisionAck(ctx, l.rec.ID, viewer, kind, s.cfg.Now(), &l.fence); err != nil {
			if errors.Is(err, ErrDecisionFenceMoved) {
				return DecisionResult{}, err
			}
			return DecisionResult{}, fmt.Errorf("record %s ack: %w", kind, err)
		}
		return DecisionResult{}, nil
	})
	return err
}

func (s *DecisionService) view(l loaded, viewer string) DecisionView {
	return DecisionView{ID: l.rec.ID, NodeID: l.rec.NodeID, ShortID: DecisionShortID(l.rec.ID), Asker: l.asker(), To: l.req.To,
		requestBody: l.rec.requestBody, Request: l.req.Payload.DecisionRequest, Card: l.card, Events: l.rec.Events,
		Answers: l.answerViews(), RaisedAt: decisionEventTime(l.rec.ID), Flags: s.flags(l, viewer)}
}

// Show returns one card. An empty viewer omits the per-viewer flags.
func (s *DecisionService) Show(ctx context.Context, ref, viewer string) (DecisionView, error) {
	l, err := s.load(ctx, ref)
	if err != nil {
		return DecisionView{}, err
	}
	return s.view(l, viewer), nil
}

// PreviewWrite catches up before a command selects a request or answer.
// The mutation still reloads the card and checks its own write fence.
func (s *DecisionService) PreviewWrite(ctx context.Context, ref string) (DecisionView, error) {
	if err := s.store.CatchUpDecisionIndex(ctx); err != nil {
		return DecisionView{}, fmt.Errorf("catch up before decision preview: %w", err)
	}
	return s.Show(ctx, ref, "")
}
