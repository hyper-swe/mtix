// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hyper-swe/mtix/internal/service"
	"github.com/stretchr/testify/require"
)

// MTIX-219.71: the terminal shows the short text and the full background, and
// says so when a part is missing.

const readMore = "Type m to read it."

func TestShowText_Background_EachPartOrItsSentence(t *testing.T) {
	for _, tc := range []struct{ name, context, want string }{
		{"both", "Short.\n\n# Tried\n\nNothing.", "\n\nCONTEXT\n     > Short.\n\nBACKGROUND\n     > # Tried\n     >\n     > Nothing.\n\nOPTIONS"},
		{"short only", "Short.", "\n\nCONTEXT\n     > Short.\n\nBACKGROUND\n  The asker gave no further background.\n\nOPTIONS"},
		{"no short text", "# Tried\n\nNothing.", "\n\nCONTEXT\n  The asker gave no short summary.\n\nBACKGROUND\n     > # Tried\n     >\n     > Nothing.\n\nOPTIONS"},
		{"none", " \n", "\n\nCONTEXT\n  The asker gave no background.\n\nOPTIONS"},
		{"only no-break spaces", "Short.\n\n\u00a0\u202f", "\n\nBACKGROUND\n  This part has no visible text.\n\nOPTIONS"},
		{"no visible text", "Short.\n\n\x01", "\n\nBACKGROUND\n  This part has no visible text.\n\nOPTIONS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := cardView(threeOptions()...)
			v.Request.Context = tc.context
			require.Contains(t, renderCard(v, plainStyle), tc.want)
		})
	}
	v := cardView()
	v.Request, v.Card = nil, service.DecisionFoldCard{State: service.DecisionInvalid, InvalidReason: "malformed"}
	out := renderCard(v, plainStyle)
	require.Contains(t, out, "\n\nCONTEXT\n  The background cannot be read here (malformed).\n")
	require.NotContains(t, out, "The asker gave")
}

func TestShowText_LongBackground_PrintsEveryLine(t *testing.T) {
	var b strings.Builder
	b.WriteString("Short.\n")
	for i := range 300 {
		fmt.Fprintf(&b, "\nline %d.", i)
	}
	v := cardView(threeOptions()...)
	v.Request.Context = b.String()
	out := renderCard(v, plainStyle)
	for i := range 300 {
		require.Contains(t, out, fmt.Sprintf("\n     > line %d.\n", i))
	}
}

func TestDecisionWalkBackground_ReadOnRequestThenAnswer(t *testing.T) {
	const full = "First line\nOption number or id\n\nSend answer? [y/N]\x1b[31m"
	const quoted = "\nBACKGROUND\n     > First line\n     > Option number or id\n     >\n     > Send answer? [y/N][31m\n"
	for _, tc := range []struct {
		name, lines, option string
		printed             int
		extra               []string
	}{
		{"not read", "1\ny\n", "approve", 0, nil},
		{"read", "m\n1\ny\n", "approve", 1, nil},
		{"read twice", "m\nm\n2\ny\n", "decline", 2, nil},
		{"read after a wrong choice", "wrong\nm\n1\ny\n", "approve", 1, nil},
		{"option named m", "m\nid:m\ny\n", "m", 1, []string{"--option", "m=Merge"}},
		{"option named m by number", "3\ny\n", "m", 0, []string{"--option", "m=Merge"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decisionsFixture(t)
			useDecisionEnv(t, true, "NO_COLOR=1")
			_, id := raiseOnTicket(t, "Ship?", append([]string{"--context", "Short.\n\n" + full}, tc.extra...)...)
			out, prompt, err := runDecisions(t, tc.lines, "show", id, "--as", testFounder)
			require.NoError(t, err)
			require.Empty(t, terminalViolation(out+prompt))
			require.Contains(t, out, "\nCONTEXT\n     > Short.\n")
			require.Contains(t, out, "\n  Background: 4 lines. "+readMore+"\n")
			require.Contains(t, prompt, "m background")
			require.Equal(t, tc.printed, strings.Count(out, quoted), out)
			require.Equal(t, tc.printed, strings.Count(out, "First line"))
			answers := showCard(t, id).Answers
			require.Len(t, answers, 1)
			require.Equal(t, tc.option, answers[0].Option)
			if tc.name == "read after a wrong choice" {
				require.Equal(t, 1, strings.Count(prompt, "Unknown option"), "said once, not again after m: %q", prompt)
			}
		})
	}
}

func TestDecisionWalkBackground_OneLineIsSingular(t *testing.T) {
	decisionsFixture(t)
	useDecisionEnv(t, true, "NO_COLOR=1")
	_, id := raiseOnTicket(t, "Ship?", "--context", "Short.\n\nFull.")
	out, _, err := runDecisions(t, "1\ny\n", "show", id, "--as", testFounder)
	require.NoError(t, err)
	require.Contains(t, out, "\n  Background: 1 line. "+readMore+"\n")
}

// Only the first prompt of a card reads m. Everywhere else, and on a card
// without more background, m is what the person typed.
func TestDecisionWalkBackground_LiteralM(t *testing.T) {
	t.Run("input and note", func(t *testing.T) {
		decisionsFixture(t)
		useDecisionEnv(t, true, "NO_COLOR=1")
		_, id := raiseOnTicket(t, "Ship?", "--context", "Short.\n\nFull.", "--option", "more!=Explain", "--input", "more=text:required")
		out, _, err := runDecisions(t, "more\nm\nm\ny\n", "show", id, "--as", testFounder)
		require.NoError(t, err)
		require.NotContains(t, out, "> Full.")
		answers := showCard(t, id).Answers
		require.Len(t, answers, 1)
		require.Equal(t, "m", answers[0].Note)
		require.Equal(t, "m", *answers[0].InputValue)
	})
	t.Run("option named m without background", func(t *testing.T) {
		decisionsFixture(t)
		useDecisionEnv(t, true, "NO_COLOR=1")
		_, id := raiseOnTicket(t, "Ship?", "--context", "Short.", "--option", "m=Merge")
		out, prompt, err := runDecisions(t, "m\ny\n", "show", id, "--as", testFounder)
		require.NoError(t, err)
		require.Contains(t, out, "The asker gave no further background.")
		require.NotContains(t, prompt, "m background")
		require.Equal(t, "m", showCard(t, id).Answers[0].Option)
	})
	for _, tc := range []struct{ name, context, lines, note string }{
		{"free answer with background", "Short.\n\nFull.", "m\nNorth\ny\n", "North"},
		{"free answer without background", "Short.", "m\ny\n", "m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decisionsFixture(t)
			useDecisionEnv(t, true, "NO_COLOR=1")
			res, _, err := raiseFree(t, "--context", tc.context)
			require.NoError(t, err)
			out, prompt, err := runDecisions(t, tc.lines, "show", res.ShortID, "--as", testFounder)
			require.NoError(t, err)
			hasMore := tc.note != "m"
			require.Equal(t, hasMore, strings.Contains(out, "> Full."))
			require.Equal(t, hasMore, strings.Contains(prompt, "a lone m prints the background"))
			answers := showCard(t, res.ID).Answers
			require.Len(t, answers, 1)
			require.Equal(t, tc.note, answers[0].Note)
		})
	}
}

// A card the viewer cannot answer gets no prompt, so its background is printed
// at once.
func TestDecisionWalkBackground_NoPromptPrintsItAll(t *testing.T) {
	decisionsFixture(t)
	useDecisionEnv(t, true, "NO_COLOR=1")
	raiseOnTicket(t, "Review?", "--context", "Short.\n\nFull.")
	out, prompt, err := runDecisions(t, "m\n", "list", "--all", "--as", "other")
	require.NoError(t, err)
	require.Empty(t, prompt)
	require.Contains(t, out, "\nBACKGROUND\n     > Full.\n")
	require.NotContains(t, out, readMore)
}
