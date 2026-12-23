// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/hyper-swe/mtix/internal/model"
)

// The two conditions below need an event this binary cannot write, or a card
// days old, so the check is run on the views directly.
func TestDecisionInvalidRow_ListsMalformedUnsupportedAndUndecodableCards(t *testing.T) {
	survey := decisionSurvey{views: []DecisionView{
		{ID: "bad", Card: DecisionFoldCard{State: DecisionInvalid, InvalidReason: "malformed"}},
		{ID: "new", Card: DecisionFoldCard{State: DecisionInvalid, InvalidReason: "unsupported"}},
		{ID: "reply", Card: DecisionFoldCard{State: DecisionOpen, UnsupportedEvents: true}},
		{ID: "gone", Card: DecisionFoldCard{State: DecisionInvalid, InvalidReason: "ticket_deleted", TicketDeleted: true}},
		{ID: "decode", Events: []DecisionFoldEvent{{DecodeErr: errors.New("bad payload")}}},
		{ID: "fine", Card: DecisionFoldCard{State: DecisionOpen}},
	}}

	row := decisionInvalidRow(survey)

	assert.Equal(t, DoctorWarn, row.Status)
	assert.Equal(t, []string{"bad", "decode", "new", "reply"}, row.Data["ids"])
	assert.Equal(t, "upgrade mtix here or on the sender of the listed decisions", row.Fix)
	assert.Equal(t, DoctorPass, decisionInvalidRow(decisionSurvey{}).Status)
}

func TestDecisionAwaitingOutcomeRow_NamesTheAsker(t *testing.T) {
	survey := decisionSurvey{views: []DecisionView{
		{ID: "stale", Asker: "agent-a", Flags: &DecisionFlags{AwaitingOutcomeStale: true}},
		{ID: "pinned", Card: DecisionFoldCard{State: DecisionApplied, PinnedAnswerID: "answer"}, Flags: &DecisionFlags{AwaitingOutcomeStale: true}},
		{ID: "fresh", Asker: "agent-b", Flags: &DecisionFlags{}},
	}}

	row := decisionAwaitingOutcomeRow(survey)

	assert.Equal(t, DoctorWarn, row.Status)
	assert.Equal(t, []string{"stale"}, row.Data["ids"])
	assert.Contains(t, row.Detail, "agent-a")
	assert.NotContains(t, row.Detail, "agent-b")
	assert.Equal(t, "ask the asker to record the outcome for the effective answer", row.Fix)
	assert.Equal(t, DoctorPass, decisionAwaitingOutcomeRow(decisionSurvey{}).Status)
}

func TestDecisionClosedUnackedRow_ListsFlaggedCards(t *testing.T) {
	row := decisionClosedUnackedRow(decisionSurvey{views: []DecisionView{
		{ID: "closed", To: "original", Flags: &DecisionFlags{ClosedWithoutYourAnswer: true}},
		{ID: "seen", Flags: &DecisionFlags{}},
	}})

	assert.Equal(t, DoctorWarn, row.Status)
	assert.Equal(t, []string{"closed"}, row.Data["ids"])
	assert.Equal(t, "mtix decisions list --all --closed-unacked --json", row.Fix)
	assert.Equal(t, DoctorPass, decisionClosedUnackedRow(decisionSurvey{}).Status)
}

func TestDecisionJournalOnlyRow_NoticesASharedTasksFile(t *testing.T) {
	row := decisionJournalOnlyRow(decisionSurvey{shared: true})

	assert.Equal(t, DoctorInfo, row.Status)
	assert.Equal(t, "use a hub or a relay to share decisions", row.Fix)
	assert.Equal(t, DoctorPass, decisionJournalOnlyRow(decisionSurvey{}).Status)
}

func TestDecisionLinkPolicyRow_ListsOpenCardsWithoutARequiredLink(t *testing.T) {
	card := func(id, category string, state DecisionState, links ...model.DecisionLink) DecisionView {
		return DecisionView{ID: id, Card: DecisionFoldCard{State: state},
			Request: &model.DecisionRequest{Category: category, Links: links}}
	}
	survey := decisionSurvey{requireLink: func(c string) bool { return c == "review" }, views: []DecisionView{
		card("lacks", "review", DecisionOpen),
		card("has", "review", DecisionOpen, model.DecisionLink{Kind: "review", URL: "http://127.0.0.1:7300/r"}),
		card("closed", "review", DecisionApplied),
		card("free", "other", DecisionOpen),
	}}

	row := decisionLinkPolicyRow(survey)

	assert.Equal(t, DoctorWarn, row.Status)
	assert.Equal(t, []string{"lacks"}, row.Data["ids"])
}

func TestDecisionHealthDeadlineAndConflict(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	card := func(id, to string, d time.Duration) DecisionView {
		return DecisionView{ID: id, To: to, Request: &model.DecisionRequest{Deadline: now.Add(d).Format(time.RFC3339)}, Card: DecisionFoldCard{State: DecisionOpen}}
	}
	s := decisionSurvey{viewer: "reader", now: now, views: []DecisionView{
		card("late", "reader", -time.Second), card("other", "another", -time.Second), card("equal", "reader", 0),
		{ID: "conflict", Card: DecisionFoldCard{State: DecisionConflicted}},
		{ID: "outcome", Card: DecisionFoldCard{OutcomeConflict: true}},
	}}
	s.views[0].Flags = &DecisionFlags{SetAside: true}
	row := decisionOverdueRow(s)
	assert.Equal(t, DoctorInfo, row.Status)
	assert.Equal(t, []string{"late"}, row.Data["ids"])
	assert.Equal(t, "mtix decisions list --state open --json", row.Fix)
	row = decisionConflictedRow(s)
	assert.Equal(t, DoctorWarn, row.Status)
	assert.Equal(t, []string{"conflict", "outcome"}, row.Data["ids"])
	assert.Equal(t, "mtix decisions show <id>", row.Fix)
}
