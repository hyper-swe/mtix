// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// MTIX-219.54 (ADR-008 section 5.5): the warning says what is known, and does
// not claim that somebody else answered.
func TestFlagWords_UnconfirmedAnswer_UsesTheAcceptedLabel(t *testing.T) {
	require.Equal(t, "answered under your id; local origin not confirmed, set aside",
		flagWords([]string{"answered_as_you_elsewhere", "set_aside"}))
}

// MTIX-219.54 test 34: the label in the rendered card and list, and in JSON.
func TestDecisionsShowAndList_UnconfirmedAnswer_PrintTheLabel(t *testing.T) {
	const flag, label = "answered_as_you_elsewhere", "answered under your id; local origin not confirmed"
	decisionsFixture(t)
	_, short := raiseOnTicket(t, "Merge it?")
	mustDecisions(t, "y\n", "answer", short, "--as", testFounder, "--option", "approve")
	list := []string{"list", "--as", testFounder, "--state", "answered"}
	// The card wraps its lines, so whitespace is joined before the comparison.
	text := func(args ...string) string { return strings.Join(strings.Fields(mustDecisions(t, "", args...)), " ") }
	listed := func() decisionCardJSON {
		var doc decisionListJSON
		require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", append(list, "--json")...)), &doc))
		require.Len(t, doc.Items, 1)
		return doc.Items[0]
	}
	require.NotContains(t, text("show", short, "--as", testFounder), label)
	require.NotContains(t, text(list...), label)
	require.Empty(t, showCard(t, short).ViewFlagLabels)
	require.Empty(t, listed().ViewFlagLabels)

	_, err := app.store.WriteDB().ExecContext(context.Background(), "DELETE FROM decision_local_proofs")
	require.NoError(t, err)
	require.Contains(t, text("show", short, "--as", testFounder), label)
	require.Contains(t, text(list...), label)
	for _, card := range []decisionCardJSON{showCard(t, short), listed()} {
		require.Contains(t, card.ViewFlags, flag)
		require.Equal(t, map[string]string{flag: label}, card.ViewFlagLabels)
	}
}
