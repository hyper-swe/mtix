// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Check the examples without running a command or opening a board.
func TestDecisionDocsCommands(t *testing.T) {
	const templates = "internal/docs/templates/"
	for _, path := range []string{
		"USERMANUAL.md", "docs/DECISIONS-API.md",
		templates + "partials/decisions_section.md.tmpl",
		templates + "skills/review.md.tmpl",
		templates + "workflows/solo.md.tmpl",
		templates + "workflows/small-team.md.tmpl",
		templates + "workflows/safety-critical.md.tmpl",
	} {
		t.Run(path, func(t *testing.T) {
			data, err := os.ReadFile("../../" + path)
			require.NoError(t, err)
			body := string(data)
			if path == "USERMANUAL.md" || strings.Contains(path, "/workflows/") || strings.Contains(path, "/skills/") {
				_, body, _ = strings.Cut(body, "## Decisions\n")
				body, _, _ = strings.Cut(body, "\n## ")
			}
			require.Contains(t, body, "mtix decisions ")
			checkDecisionExamples(t, body)
		})
	}
}

func TestDecisionBackgroundGuidance(t *testing.T) {
	check := func(t *testing.T, body string) {
		t.Helper()
		text := strings.Join(strings.Fields(strings.ToLower(body)), " ")
		require.NotContains(t, text, "keep the card short")
		for _, phrase := range []string{
			"the situation", "what was tried", "cost and risk of each option",
			"what happens without an answer", "where the evidence is",
			"never include secrets, passwords, tokens, keys or private personal data.",
			"--context ", "--context-file background.md",
		} {
			require.Contains(t, text, phrase)
		}
	}
	// The person keeps a card: the new question comes before the withdrawal.
	manual, err := os.ReadFile("../../USERMANUAL.md")
	require.NoError(t, err)
	require.NotContains(t, string(manual), "withdraw it before raising")
	t.Run("raise help", func(t *testing.T) { check(t, newDecisionsRaiseCmd().Long) })
	for _, path := range []string{
		"USERMANUAL.md", "docs/CLI_REFERENCE.md", "docs/AGENTS.md",
		"internal/docs/templates/partials/decisions_section.md.tmpl",
		".claude-plugin/skills/mtix-multi-agent.md", ".codex-plugin/skills/multi-agent/SKILL.md",
	} {
		t.Run(path, func(t *testing.T) {
			data, err := os.ReadFile("../../" + path)
			require.NoError(t, err)
			heading := "<!-- AUTO-GENERATED: DECISIONS -->"
			switch path {
			case "USERMANUAL.md":
				heading = "### Raising"
			case "docs/CLI_REFERENCE.md":
				heading = "## raise"
			}
			_, body, found := strings.Cut("\n"+string(data), "\n"+heading+"\n")
			require.True(t, found, "missing %s", heading)
			body, _, _ = strings.Cut(body, "\n##")
			check(t, body)
		})
	}
}

func checkDecisionExamples(t *testing.T, body string) {
	t.Helper()
	body = strings.ReplaceAll(body, "\\\n", " ")
	calls := regexp.MustCompile("\\bmtix [a-z][^`#\\n]*")
	// The examples use double quotes for multi-word arguments, including
	// id="label|consequence", and angle brackets for placeholders.
	word := regexp.MustCompile(`(?:[^\s"<]+|"[^"]*"|<[^>]+>)+`)
	matches := calls.FindAllString(body, -1)
	require.NotEmpty(t, matches, "no command examples parsed")
	for _, call := range matches {
		require.NoError(t, validateDecisionExample(word.FindAllString(call, -1)[1:]), call)
	}
}

func validateDecisionExample(args []string) error {
	cmd, rest, err := newRootCmd().Find(args)
	if err != nil {
		return err
	}
	if err := cmd.ParseFlags(rest); err != nil {
		return err
	}
	if err := cmd.ValidateRequiredFlags(); err != nil {
		return err
	}
	if err := cmd.ValidateArgs(cmd.Flags().Args()); err != nil {
		return err
	}
	if !cmd.Runnable() && cmd.Flags().NArg() != 0 {
		return fmt.Errorf("unexpected arguments to %s", cmd.CommandPath())
	}
	if cmd.HasParent() && cmd.Parent().Name() == "decisions" && (cmd.Name() == "list" || cmd.Name() == "history") {
		return validateDecisionListState(cmd, cmd.Name() == "history")
	}
	return nil
}

func TestDecisionDocsRejectInvalidCalls(t *testing.T) {
	for _, tc := range []struct{ call, want string }{
		{"inbox", "agent"},
		{"decisions list --state OPEN", "--state"},
		{"decisions history --state open", "--state"},
	} {
		require.ErrorContains(t, validateDecisionExample(strings.Fields(tc.call)), tc.want, tc.call)
	}
}

func TestDecisionDocs_LocalActions_ExplainLegacyAndAttention(t *testing.T) {
	for _, path := range []string{"USERMANUAL.md", "internal/docs/templates/partials/decisions_section.md.tmpl", "docs/AGENTS.md", ".claude-plugin/skills/mtix-multi-agent.md", ".codex-plugin/skills/multi-agent/SKILL.md"} {
		data, err := os.ReadFile("../../" + path)
		require.NoError(t, err)
		for _, phrase := range []string{"mtix decisions list --legacy", "mtix decisions ack-closed --before", "decisions.awaiting_outcome_days", "mtix_decision_list"} {
			require.True(t, strings.Contains(string(data), phrase), "%s: missing %s", path, phrase)
		}
	}
}
