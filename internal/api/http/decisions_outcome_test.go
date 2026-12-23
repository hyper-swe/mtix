// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// The members of a card that come from its later journal events: outcome,
// withdrawn and superseded_by (MTIX-219.18).

func journalEvent(id, author, kind string) service.DecisionFoldEvent {
	e := service.DecisionFoldEvent{ID: id, Author: author}
	e.Payload.Kind = kind
	return e
}

func outcomeEvent(id, author, answer, result string) service.DecisionFoldEvent {
	e := journalEvent(id, author, "outcome")
	e.Payload.DecisionOutcome = &model.DecisionOutcome{Answer: answer, Result: result}
	return e
}

// repeatable gives e the request key and payload hash by which the fold groups
// repeats of one event.
func repeatable(e service.DecisionFoldEvent, key, hash string) service.DecisionFoldEvent {
	e.Payload.RequestKey, e.PayloadSHA256 = key, hash
	return e
}

func withdrawEvent(author, code string) service.DecisionFoldEvent {
	e := journalEvent("w-"+author, author, "withdraw")
	e.Payload.Target = decTestID
	e.Payload.DecisionWithdraw = &model.DecisionWithdraw{ReasonCode: code}
	return e
}

func requestAgain(id, author, key, replaces string) service.DecisionFoldEvent {
	e := journalEvent(id, author, "request")
	e.Payload.DecisionRequest = &model.DecisionRequest{Question: "Proceed now?", Key: key, Supersedes: []string{replaces}}
	return e
}

// shownCard is the card that GET /api/v1/decisions/{id} returns for v.
func shownCard(t *testing.T, v service.DecisionView) map[string]any {
	t.Helper()
	s := newDecisionServer(t, "127.0.0.1", &stubDecisionAPI{view: v})
	w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions/" + decTestID})
	require.Equal(t, http.StatusOK, w.Code)
	return decodeMap(t, w)
}

// An applied card shows the outcome of its pinned answer, not simply the last
// one and never the outcome of another answer.
func TestDecisionRESTShow_Outcome_BelongsToThePinnedAnswer(t *testing.T) {
	answer := repeatable(journalEvent("a1", "user", "answer"), "k1", "h1")
	repeat := repeatable(journalEvent("a1-repeat", "user", "answer"), "k1", "h1")
	tests := []struct {
		name, pin      string
		events         []service.DecisionFoldEvent
		answer, result string // "" = no outcome on the card
	}{
		{"no outcome", "", nil, "", ""},
		{"no pin: the latest", "", []service.DecisionFoldEvent{outcomeEvent("o1", "asker", "a1", "refused"), outcomeEvent("o2", "asker", "a2", "refused")}, "a2", "refused"},
		{"refused after the pin", "a1", []service.DecisionFoldEvent{outcomeEvent("o1", "asker", "a1", "applied"), outcomeEvent("o2", "asker", "a2", "refused")}, "a1", "applied"},
		{"refused before the pin", "a1", []service.DecisionFoldEvent{outcomeEvent("o1", "asker", "a1", "refused"), outcomeEvent("o2", "asker", "a1", "applied")}, "a1", "applied"},
		{"another answer applied first", "a1", []service.DecisionFoldEvent{outcomeEvent("o1", "asker", "a2", "applied"), outcomeEvent("o2", "asker", "a1", "applied")}, "a1", "applied"},
		{"pin named by a repeat", "a1", []service.DecisionFoldEvent{answer, repeat, outcomeEvent("o1", "asker", "a2", "applied"), outcomeEvent("o2", "asker", "a1-repeat", "applied")}, "a1-repeat", "applied"},
		{"only another answer applied", "a1", []service.DecisionFoldEvent{answer, outcomeEvent("o1", "asker", "a2", "applied")}, "", ""},
		{"written by someone else", "", []service.DecisionFoldEvent{outcomeEvent("o1", "other", "a1", "applied")}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := fixtureView()
			v.Card.PinnedAnswerID = tt.pin
			v.Events = append(v.Events, tt.events...)
			got := shownCard(t, v)
			assert.Len(t, got["timeline"], 1+len(tt.events), "the timeline keeps every event")
			if tt.answer == "" {
				assert.Nil(t, got["outcome"])
				return
			}
			outcome, ok := got["outcome"].(map[string]any)
			require.True(t, ok, "the card has an outcome")
			assert.Equal(t, tt.answer, outcome["answer"])
			assert.Equal(t, tt.result, outcome["result"])
		})
	}
}

func TestDecisionRESTShow_WithdrawnAndSupersededBy_CountTheAskerOnly(t *testing.T) {
	v := fixtureView()
	v.Events = append(v.Events, withdrawEvent("other", "other"), requestAgain("r-other", "other", "", decTestID), requestAgain("r-unrelated", "asker", "", "another-id"))
	v.Card = service.FoldDecisions(v.Events, nil)[v.ID]
	got := shownCard(t, v)
	assert.Nil(t, got["withdrawn"])
	assert.Equal(t, []any{}, got["superseded_by"])

	v.Events = append(v.Events, withdrawEvent("asker", "no_longer_needed"), requestAgain("r-asker", "asker", "", decTestID))
	v.Card = service.FoldDecisions(v.Events, nil)[v.ID]
	require.Equal(t, service.DecisionWithdrawn, v.Card.State)
	got = shownCard(t, v)
	withdrawn, ok := got["withdrawn"].(map[string]any)
	require.True(t, ok, "the card has a withdrawal")
	assert.Equal(t, "no_longer_needed", withdrawn["reason_code"])
	assert.Equal(t, []any{"r-asker"}, got["superseded_by"])
}

// The fold skips malformed, unsupported and redacted events, so the card shows
// nothing from them. They stay on the timeline.
func TestDecisionRESTShow_EventsTheFoldSkips_GiveNoMembers(t *testing.T) {
	events := map[string]service.DecisionFoldEvent{
		"outcome":       outcomeEvent("o1", "asker", "a1", "refused"),
		"withdrawn":     withdrawEvent("asker", "no_longer_needed"),
		"superseded_by": requestAgain("r-asker", "asker", "", decTestID),
	}
	reasons := map[string]func(*service.DecisionFoldEvent){
		"malformed":   func(e *service.DecisionFoldEvent) { e.DecodeErr = errors.New("bad payload") },
		"unsupported": func(e *service.DecisionFoldEvent) { e.DecodeErr = model.ErrDecisionUnsupported },
		"redacted":    func(e *service.DecisionFoldEvent) { e.Redacted = true },
	}
	for member, event := range events {
		for reason, spoil := range reasons {
			t.Run(member+"/"+reason, func(t *testing.T) {
				e := event
				spoil(&e)
				v := fixtureView()
				v.Events = append(v.Events, e)
				v.Card = service.FoldDecisions(v.Events, nil)[v.ID]
				got := shownCard(t, v)
				assert.Empty(t, got[member])
				assert.Len(t, got["timeline"], 2)
			})
		}
	}
}

// superseded_by follows the fold: a request with another key does not replace
// this one, and a repeat of a replacing request is listed once.
func TestDecisionRESTShow_SupersededBy_FollowsTheFold(t *testing.T) {
	v := fixtureView()
	v.Events = append(v.Events, requestAgain("r-key", "asker", "another-key", decTestID),
		repeatable(requestAgain("r1", "asker", "", decTestID), "k1", "h1"),
		repeatable(requestAgain("r1-repeat", "asker", "", decTestID), "k1", "h1"))
	v.Card = service.FoldDecisions(v.Events, nil)[v.ID]
	assert.Equal(t, []any{"r1"}, shownCard(t, v)["superseded_by"])
}
