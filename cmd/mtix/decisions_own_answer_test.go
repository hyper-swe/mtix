// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// MTIX-219.76: "answer --own --note" sends an own answer on a card with options.
func TestDecisionsAnswer_Own(t *testing.T) {
	decisionsFixture(t)
	_, short := raiseOnTicket(t, "Merge the run?")

	for name, args := range map[string][]string{
		"own without note":    {"--own"},
		"own with option":     {"--own", "--note", "wait", "--option", "approve"},
		"own with input":      {"--own", "--note", "wait", "--input-value", "x"},
		"note without choice": {"--note", "wait"},
	} {
		_, prompt, err := runDecisions(t, "y\n", append([]string{"answer", short, "--as", testFounder}, args...)...)
		require.Error(t, err, name)
		assert.NotContains(t, prompt, "[y/N]", name)
	}
	assert.Equal(t, "open", showCard(t, short).State, "no refused call wrote an answer")

	mustDecisions(t, "y\n", "answer", short, "--as", testFounder, "--own", "--note", "Neither: wait for the audit.")
	card := showCard(t, short)
	assert.Equal(t, "answered", card.State)
	require.Len(t, card.Answers, 1)
	assert.Empty(t, card.Answers[0].Option)
	assert.Equal(t, "Neither: wait for the audit.", card.Answers[0].Note)
	assert.Equal(t, "own", card.Answers[0].AnswerForm)
	require.NotNil(t, card.EffectiveAnswer)
	assert.Equal(t, "own", card.EffectiveAnswer.AnswerForm)

	shown := mustDecisions(t, "", "show", short, "--as", testFounder)
	assert.Contains(t, shown, "own answer by "+testFounder)
}

// The interactive prompt offers an own answer under "+".
func TestDecisionWalkOwnAnswer(t *testing.T) {
	decisionsFixture(t)
	_, id := raiseOnTicket(t, "Ship?")

	_, prompt, err := runDecisions(t, "+\nwait for the audit\ny\n", "show", id, "--as", testFounder)
	require.NoError(t, err)

	assert.Contains(t, prompt, "Own answer, none of the listed options")
	answers := showCard(t, id).Answers
	require.Len(t, answers, 1)
	assert.Empty(t, answers[0].Option)
	assert.Equal(t, "wait for the audit", answers[0].Note)
}

// A fresh request key is a new answer: it is refused before the confirmation.
// A key that already wrote the answer is a retry and returns it (MTIX-219.76).
func TestDecisionsAnswer_Own_FreshKeyIsCheckedAndRetryReturns(t *testing.T) {
	decisionsFixture(t)
	_, short := raiseOnTicket(t, "Merge the run?")
	answer := []string{"answer", short, "--as", testFounder, "--note", "wait for the audit"}

	_, prompt, err := runDecisions(t, "y\n", append(answer, "--request-key", "fresh-1")...)
	require.Error(t, err)
	assert.NotContains(t, prompt, "[y/N]")
	assert.Equal(t, "open", showCard(t, short).State)

	own := append(answer, "--own", "--request-key", "own-1")
	mustDecisions(t, "y\n", own...)
	mustDecisions(t, "y\n", own...)
	assert.Len(t, showCard(t, short).Answers, 1)
}
