// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// MTIX-219.71: what guides a writer of a decision background, and a request
// that has none.

const noSecretsRule = "Never include secrets, passwords, tokens, keys or private personal data"

func readGuidanceFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile("../../" + path) //nolint:gosec // G304: fixed test paths.
	require.NoError(t, err)
	return string(data)
}

func TestDecisionGuidance_ForbidsSecretsInTheBackground(t *testing.T) {
	assert.Contains(t, newDecisionsRaiseCmd().Long, noSecretsRule, "raise help")
	for _, path := range []string{
		"USERMANUAL.md", "docs/AGENTS.md",
		"internal/docs/templates/partials/decisions_section.md.tmpl",
		"internal/docs/templates/skills/review.md.tmpl",
		"internal/docs/templates/workflows/solo.md.tmpl",
		".claude-plugin/skills/mtix-multi-agent.md",
		".codex-plugin/skills/multi-agent/SKILL.md",
		".claude-plugin/skills/mtix-review.md",
		".codex-plugin/skills/review/SKILL.md",
	} {
		assert.Contains(t, readGuidanceFile(t, path), noSecretsRule, path)
	}
}

func TestDecisionGuidance_ShowsAWorkedBackground(t *testing.T) {
	for _, path := range []string{
		"USERMANUAL.md",
		"internal/docs/templates/partials/decisions_section.md.tmpl",
		".claude-plugin/skills/mtix-multi-agent.md",
		".codex-plugin/skills/multi-agent/SKILL.md",
	} {
		body := readGuidanceFile(t, path)
		// Situation, what was tried, cost and risk, no answer, evidence.
		for _, part := range []string{
			"We replayed four sample boards.", "We tried a converter", "costs a day and risks",
			"Without an answer we", "compatibility report on the ticket",
		} {
			assert.Contains(t, body, part, path)
		}
	}
}

func TestDecisionManual_DescribesTheHistoryPage(t *testing.T) {
	_, section, found := strings.Cut(readGuidanceFile(t, "USERMANUAL.md"), "\n### The history page\n")
	require.True(t, found)
	section, _, _ = strings.Cut(section, "\n### ")
	for _, part := range []string{"/decisions/history", "Search history", "Apply filters", "Load more", "closing time"} {
		assert.Contains(t, section, part)
	}
}

// A request stored without a background (as earlier releases wrote when none
// was given) is still shown and can still be answered.
func TestDecisionsShow_RequestWithoutBackground_IsShownAndAnswered(t *testing.T) {
	decisionsFixture(t)
	var raised decisionResultJSON
	raw := mustDecisions(t, "", "raise", "TEST-1", "--as", testAsker, "--to", testFounder, "--question", "Keep the reader?", "--json")
	require.NoError(t, json.Unmarshal([]byte(raw), &raised))

	out := mustDecisions(t, "", "show", raised.ShortID, "--as", testFounder)
	require.Contains(t, out, "Keep the reader?")

	mustDecisions(t, "y\n", "answer", raised.ShortID, "--as", testFounder, "--note", "Yes")
	out = mustDecisions(t, "", "show", raised.ShortID, "--as", testFounder)
	require.Contains(t, out, "Note:\n     > Yes")
}
