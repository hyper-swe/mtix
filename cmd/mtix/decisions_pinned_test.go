// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

func TestDecisionsListStateNames(t *testing.T) {
	// Written out on purpose: a state dropped from service.DecisionStates must
	// fail here, not shrink the expectation (ADR-008 section 3.4).
	states := []string{"invalid", "applied", "withdrawn", "superseded", "conflicted", "answered", "open"}
	decisionsFixture(t)
	mustDecisions(t, "", "list", "--as", testFounder)
	for _, state := range states {
		mustDecisions(t, "", "list", "--as", testFounder, "--state", state)
	}
	for _, bad := range []string{"oops", "OPEN", ""} {
		_, _, err := runDecisions(t, "", "list", "--as", testFounder, "--state", bad)
		require.ErrorIs(t, err, model.ErrInvalidInput)
		require.ErrorContains(t, err, "--state")
		for _, state := range states {
			require.ErrorContains(t, err, state)
		}
	}
}

// Concurrent checkouts can contribute events that a local writer would refuse.
func appendCardEvent(t *testing.T, author string, p model.DecisionPayload) string {
	t.Helper()
	raw, err := json.Marshal(p)
	require.NoError(t, err)
	_, err = model.DecodeDecision(raw, author, true)
	require.NoError(t, err)
	to := testFounder
	if p.Kind == "answer" {
		to = testAsker
	}
	// An answer is stored only against the request it was checked against.
	digest := ""
	if p.Kind == "answer" {
		digest = requestDigest(t, p.Target)
	}
	res, err := app.store.WriteDecisionComment(context.Background(), sqlite.DecisionCommentWrite{
		Target: p.Target, Author: author, To: to, RequestSHA256: digest,
		Build: func(sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			return sqlite.DecisionCommentBuilt{Payload: raw, Body: "Decision update"}, nil
		},
	})
	require.NoError(t, err)
	return res.EventID
}

// requestDigest is the digest of the request that an answer names.
func requestDigest(t *testing.T, id string) string {
	t.Helper()
	j, err := app.store.LoadDecisionJournal(context.Background(), id)
	require.NoError(t, err)
	require.NotEmpty(t, j.Events)
	d, err := model.DecodeDecision(j.Events[0].Decision, j.Events[0].Author, false)
	require.NoError(t, err)
	return d.PayloadSHA256
}

func postCardOutcome(t *testing.T, target, answer, author, result, key string) string {
	t.Helper()
	o := &model.DecisionOutcome{Answer: answer, Result: result}
	if result == "applied" {
		o.Receipt = &model.DecisionReceipt{Ledger: key}
	} else {
		o.Refusal = &model.DecisionRefusal{Text: key}
		o.SeenAnswers = []string{answer}
	}
	return appendCardEvent(t, author, model.DecisionPayload{
		DecisionHeader: model.DecisionHeader{V: 1, Kind: "outcome", RequestKey: key},
		Target:         target, DecisionOutcome: o,
	})
}

func TestDecisionsShowPinnedOutcome(t *testing.T) {
	decisionsFixture(t)
	for _, tc := range []struct {
		first, last, author string
		wantFirst           bool
	}{
		{"applied", "refused", testAsker, true},
		{"applied", "applied", testAsker, true},
		{"refused", "applied", testAsker, false},
		{"refused", "refused", testAsker, false},
		{"refused", "applied", "other", true},
	} {
		t.Run(tc.first+"-"+tc.last+"-"+tc.author, func(t *testing.T) {
			id, short := raiseOnTicket(t, t.Name())
			mustDecisions(t, "y\n", "answer", short, "--as", testFounder, "--option", "approve")
			answer := showCard(t, short).Answers[0].ID
			first := postCardOutcome(t, id, answer, testAsker, tc.first, short+"-one")
			last := postCardOutcome(t, id, answer, tc.author, tc.last, short+"-two")
			if tc.wantFirst {
				last, tc.last = first, tc.first
			}
			checkShownOutcome(t, short, last, tc.last, answer)
		})
	}
}

func checkShownOutcome(t *testing.T, short, event, result, answer string) {
	t.Helper()
	card := showCard(t, short)
	require.NotNil(t, card.Outcome)
	require.Equal(t, event, card.Outcome.EventID)
	require.Equal(t, testAsker, card.Outcome.Author)
	require.Equal(t, result, card.Outcome.Result)
	require.Equal(t, answer, card.Outcome.Answer)
	out := mustDecisions(t, "", "show", short, "--as", testFounder)
	require.Contains(t, out, result+" for answer "+shortEvent(answer))
}

func TestDecisionsShowTwoAppliedAnswers(t *testing.T) {
	decisionsFixture(t)
	id, short := raiseOnTicket(t, "Pick one")
	mustDecisions(t, "y\n", "answer", short, "--as", testFounder, "--option", "approve")
	svc, err := service.NewDecisionService(service.NewSQLiteDecisionStore(app.store), service.DecisionConfig{Now: app.decisionEnv.now})
	require.NoError(t, err)
	v, err := svc.Show(context.Background(), id, testFounder)
	require.NoError(t, err)
	require.Len(t, v.Events, 2)
	a := v.Events[1]
	p := a.Payload
	p.Option, p.RequestKey = "decline", "second-answer"
	b := appendCardEvent(t, testFounder, p)
	low, high := min(a.ID, b), max(a.ID, b)
	postCardOutcome(t, id, high, testAsker, "applied", "other-first")
	want := postCardOutcome(t, id, low, testAsker, "applied", "pinned")
	postCardOutcome(t, id, high, testAsker, "applied", "other-last")
	checkShownOutcome(t, short, want, "applied", low)
}

func TestDecisionsJSONInvalidStateStderr(t *testing.T) {
	decisionsFixture(t)
	out, diagnostic, err := runDecisions(t, "", "list", "--as", testFounder, "--state", "OPEN", "--json")
	require.ErrorIs(t, err, model.ErrInvalidInput)
	require.Empty(t, out)
	var stderr strings.Builder
	stderr.WriteString(diagnostic)
	printFinalError(&stderr, err)
	require.Contains(t, stderr.String(), "--state")
	for _, state := range service.DecisionStates() {
		require.Contains(t, stderr.String(), string(state))
	}
}
