// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/testutil"
)

// MTIX-219.9 hostile output: stored decision text (question, context, option
// label, consequence, note, asker) never reaches a terminal as a control,
// escape, bidirectional or invisible character; --json keeps the exact value.

func TestDecisionsHostileText_NeverReachesTerminal(t *testing.T) {
	decisionsFixture(t)
	accepted := 0
	for _, f := range testutil.HostileText() {
		if len(f.Value) > 4096 {
			continue // a size-cap fixture, covered by the model's own bounds tests
		}
		out, _, err := runDecisions(t, "", "raise", "TEST-1", "--as", testAsker, "--to", testFounder, "--json",
			"--question", f.Value, "--context", f.Value, "--option", "a="+f.Value+"|"+f.Value)
		if err != nil {
			continue // refused at write time (for example a NUL): nothing is stored
		}
		accepted++
		var res decisionResultJSON
		require.NoError(t, json.Unmarshal([]byte(out), &res), f.Name)

		for _, args := range [][]string{{"list", "--as", testFounder}, {"show", res.ShortID, "--as", testFounder},
			{"list", "--as", testFounder, "--state", "open"}} {
			text := mustDecisions(t, "", args...)
			assert.Empty(t, terminalViolation(text), "%s: %v", f.Name, args)
		}
		var card decisionCardJSON
		require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", "show", res.ShortID, "--json")), &card), f.Name)
		assert.NotEmpty(t, card.Question, f.Name)
	}
	require.Positive(t, accepted, "at least one hostile fixture is storable")
}

func TestDecisionsHostileAnswerPrompt_NeverReachesTerminal(t *testing.T) {
	decisionsFixture(t)
	for _, f := range testutil.HostileText() {
		if len(f.Value) > 4096 {
			continue
		}
		out, _, err := runDecisions(t, "", "raise", "TEST-1", "--as", testAsker, "--to", testFounder, "--json",
			"--question", f.Value, "--option", `approve="Yes"`)
		if err != nil {
			continue
		}
		var res decisionResultJSON
		require.NoError(t, json.Unmarshal([]byte(out), &res))
		stdout, prompt, _ := runDecisions(t, "n\n", "answer", res.ShortID, "--as", testFounder, "--option", "approve", "--note", f.Value)
		assert.NotEmpty(t, prompt, "%s: the prompt is shown on stderr", f.Name)
		assert.Empty(t, terminalViolation(prompt+stdout), f.Name)
	}
}

func TestDecisionsErrorsEchoNoControlBytes(t *testing.T) {
	decisionsFixture(t)
	for _, f := range testutil.HostileIDs() {
		_, _, err := runDecisions(t, "", "answer", f.Value, "--as", testFounder, "--option", "approve")
		require.Error(t, err, f.Name)
		assert.Empty(t, terminalViolation(err.Error()), "%s: %q", f.Name, err.Error())
	}
}
