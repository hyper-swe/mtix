// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// MTIX-219.38: the human card through the real command. This file uses nothing
// of the layout code, so on a tree without it these tests run and fail.

func lastLine(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	return lines[len(lines)-1]
}

func TestDecisionsShow_Piped_PrintsPlainSectionsAndOptionBlocks(t *testing.T) {
	decisionsFixture(t)
	raised := mustDecisions(t, "", "raise", "TEST-1", "--as", testAsker, "--to", testFounder, "--question", "Merge the run?", "--context", "Why now.",
		"--option", "approve=Merge it|Ships today", "--option", "decline=Do not merge", "--recommend", "approve", "--reason", "Tests pass.")
	short := strings.Fields(raised)[1] // "Raised d-... on ..."
	useDecisionEnv(t, false)
	out := mustDecisions(t, "", "show", short, "--as", testFounder)
	for _, want := range []string{"DECISION " + short + "\n\n  Status    OPEN\n", "\n\nQUESTION\n  Merge the run?\n", "\n\nCONTEXT\n  Why now.\n",
		"\n\nOPTIONS (2)\n\n  1. Merge it\n     ** RECOMMENDED **\n     id: approve\n     If chosen: Ships today\n\n  2. Do not merge\n     id: decline\n",
		"\n\nRECOMMENDATION\n  Option 1, Merge it. Tests pass.\n"} {
		assert.Contains(t, out, want)
	}
	assert.NotContains(t, out, "\x1b")
}

func TestDecisionsShow_LongContext_PrintsEveryLine(t *testing.T) {
	decisionsFixture(t)
	var context strings.Builder
	for n := range 60 {
		fmt.Fprintf(&context, "Context line %d\n", n+1)
	}
	_, short := raiseOnTicket(t, "Read it all?", "--context", context.String())
	useDecisionEnv(t, false)
	out := mustDecisions(t, "", "show", short, "--as", testFounder)
	for n := range 60 {
		assert.Contains(t, out, fmt.Sprintf("\n  Context line %d\n", n+1))
	}
}

// The last line of an open card is the command that answers it; after the
// answer it names the state instead.
func TestDecisionsShow_LastLine_AnswersAnOpenDecisionOnly(t *testing.T) {
	decisionsFixture(t)
	_, choice := raiseOnTicket(t, "Merge the run?")
	assert.Equal(t, "To answer: mtix decisions answer "+choice+" --option <option id>", lastLine(mustDecisions(t, "", "show", choice, "--as", testFounder)))
	mustDecisions(t, "y\n", "answer", choice, "--as", testFounder, "--option", "approve")
	assert.Equal(t, "This decision is ANSWERED.", lastLine(mustDecisions(t, "", "show", choice, "--as", testFounder)))

	raised := mustDecisions(t, "", "raise", "TEST-1", "--as", testAsker, "--to", testFounder, "--question", "What name?")
	free := strings.Fields(raised)[1] // "Raised d-... on ..."
	assert.Equal(t, "To answer: mtix decisions answer "+free+` --note "<your answer>"`, lastLine(mustDecisions(t, "", "show", free, "--as", testFounder)))
	mustDecisions(t, "y\n", "answer", free, "--as", testFounder, "--note", "<your answer>")
	assert.Equal(t, "This decision is ANSWERED.", lastLine(mustDecisions(t, "", "show", free, "--as", testFounder)))

	_, gone := raiseOnTicket(t, "Withdraw me?")
	mustDecisions(t, "", "withdraw", gone, "--as", testAsker, "--reason-code", "no_longer_needed")
	assert.Equal(t, "This decision is WITHDRAWN.", lastLine(mustDecisions(t, "", "show", gone, "--as", testFounder)))
}

func TestDecisionsShow_Terminal_ColorsUnlessNoColor(t *testing.T) {
	decisionsFixture(t)
	_, short := raiseOnTicket(t, "Merge the run?")
	useDecisionEnv(t, true, "TERM=xterm")
	header := "\n\x1b[1;36mQUESTION\x1b[0m\n"
	if runtime.GOOS == "windows" {
		header = "\nQUESTION\n" // no color on Windows
	}
	assert.Contains(t, mustDecisions(t, "", "show", short, "--as", testFounder), header)
	for _, off := range []string{"NO_COLOR=1", "NO_COLOR=", "TERM=dumb"} {
		useDecisionEnv(t, true, off)
		assert.NotContains(t, mustDecisions(t, "", "show", short, "--as", testFounder), "\x1b", off)
	}
}

func TestDecisionsShow_WrapPreservesOriginalSpacing(t *testing.T) {
	decisionsFixture(t)
	for _, width := range []int{80, 120} {
		useDecisionEnv(t, true, "NO_COLOR=1")
		app.decisionEnv.width = func() int { return width }
		indent := strings.Repeat(" ", width-12)
		body := "first\n" + strings.Repeat(" ", width+1) + "\n" +
			indent + "a  b  c   more\n" + indent + "    short next\n" +
			"quoted \"a  b\" " + strings.Repeat("word ", 30)
		_, short := raiseOnTicket(t, fmt.Sprintf("Spacing at %d?", width), "--context", body)
		out := mustDecisions(t, "", "show", short, "--as", testFounder)
		prefix := "  " + indent
		assert.Contains(t, out, "\n  first\n\n"+prefix+"a  b  c\n"+prefix+"more\n"+prefix+"short next\n  quoted \"a  b\" word")
	}
}
