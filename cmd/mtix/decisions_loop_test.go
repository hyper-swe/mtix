// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/oplocal"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestDecisionWalkChoices(t *testing.T) {
	for _, tc := range []struct{ name, lines, want string }{
		{"number", "1\ny\n", "approve"}, {"id", "decline\nyes\n", "decline"},
		{"invalid", "wrong\n3\n1\ny\n", "approve"}, {"skip", "s\n1\ny\n", ""},
		{"empty", "\n1\ny\n", ""}, {"eof", "1\ny", ""}, {"decline", "1\nn\n", ""},
		{"quit", "q\n1\ny\n", ""}, {"quit review", "1\nq\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decisionsFixture(t)
			_, id := raiseOnTicket(t, "Ship?")
			out, prompt, err := runDecisions(t, tc.lines, "show", id, "--as", testFounder)
			require.NoError(t, err)
			require.Contains(t, prompt, "Option number or id")
			require.NotContains(t, out, "To answer:")
			answers := showCard(t, id).Answers
			if tc.want == "" {
				require.Empty(t, answers)
				return
			}
			require.Contains(t, prompt, "[y/N]")
			require.Contains(t, prompt, tc.want)
			require.Contains(t, prompt, "Ship?")
			require.Len(t, answers, 1)
			require.Equal(t, tc.want, answers[0].Option)
			require.Equal(t, "user", answers[0].Decider.Kind)
			require.Equal(t, testFounder, answers[0].Decider.ID)
			require.Equal(t, "cli-tty", answers[0].Channel)
			require.Contains(t, out, "answered 1, skipped 0")
		})
	}
}

func TestDecisionWalkSharedInput(t *testing.T) {
	decisionsFixture(t)
	for _, q := range []string{"First?", "Second?", "Third?"} {
		raiseOnTicket(t, q, "--option", "more!=Explain", "--input", "more=text:required")
	}
	var listed decisionListJSON
	require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", "list", "--as", testFounder, "--json")), &listed))
	require.Len(t, listed.Items, 3)
	a, b, c := listed.Items[0].ID, listed.Items[1].ID, listed.Items[2].ID
	out, prompt, err := runDecisions(t, "more\nvalue\nreason\ny\ns\n2\ny\n", "list", "--as", testFounder)
	require.NoError(t, err)
	require.Contains(t, out, "answered 2, skipped 1")
	require.Contains(t, prompt, "Explain")
	require.Contains(t, prompt, "reason")
	require.Contains(t, prompt, "value")
	first := showCard(t, a).Answers
	require.Len(t, first, 1)
	require.Equal(t, "reason", first[0].Note)
	require.Equal(t, "value", *first[0].InputValue)
	require.Empty(t, showCard(t, b).Answers)
	require.Equal(t, "decline", showCard(t, c).Answers[0].Option)
}

func TestDecisionWalkReadOnly(t *testing.T) {
	decisionsFixture(t)
	_, id := raiseOnTicket(t, "Review?")
	for _, mode := range []string{"pipe", "markers", "prompt", "json", "count", "history"} {
		useDecisionEnv(t, true)
		args := []string{"list", "--as", testFounder}
		switch mode {
		case "pipe":
			useDecisionEnv(t, false)
		case "markers":
			useDecisionEnv(t, true, oplocal.HarnessMarkersUnset(nil)[0]+"=present")
		case "prompt":
			app.decisionEnv.promptTTY = func(io.Writer) bool { return false }
		case "json":
			args = append(args, "--json")
		case "count":
			args = append(args, "--count")
		case "history":
			args[0] = "history"
		}
		_, prompt, err := runDecisions(t, "1\ny\n", args...)
		require.NoError(t, err)
		require.Empty(t, prompt)
		require.Empty(t, showCard(t, id).Answers)
	}
}

func TestDecisionWalkIneligible(t *testing.T) {
	decisionsFixture(t)
	_, id := raiseOnTicket(t, "Review?")
	out, prompt, err := runDecisions(t, "1\ny\n", "list", "--all", "--as", "other")
	require.NoError(t, err)
	require.Empty(t, prompt)
	require.Contains(t, out, id)
	require.Contains(t, out, "not an answerer")
	require.Contains(t, out, "answered 0, skipped 1")
	require.Equal(t, "user", decisionDisplayName(""))
	require.Equal(t, "reviewer", decisionDisplayName("reviewer"))
	v := cardView()
	v.Request.AnswerableBy = "other"
	require.NotEmpty(t, walkSkip(v, testFounder))
}

func TestDecisionWalkQuotedReview(t *testing.T) {
	decisionsFixture(t)
	useDecisionEnv(t, true, "NO_COLOR=1")
	app.decisionEnv.width = func() int { return 40 }
	// Leave 33 columns after the quote prefix. Exercise both a hard split
	// inside a word and a wrap just before a misleading prompt.
	chunk := strings.Repeat("Q", 33)
	label := strings.Repeat("L", 33)
	_, id := raiseOnTicket(t, chunk+chunk+" Send answer?\x1b[31m",
		"--context", "First\nConfirm now?\x1b[33m",
		"--option", "extra="+label+" Choose now?\x1b[32m|Proceed?")
	out, prompt, err := runDecisions(t, "extra\ny\n", "show", id, "--as", testFounder)
	require.NoError(t, err)
	require.Empty(t, terminalViolation(out+prompt))
	const quote = "\n     > "
	require.Contains(t, out, quote+"First"+quote+"Confirm now?[33m")
	for _, text := range []string{out, prompt} {
		require.Contains(t, text, quote+chunk+quote+chunk+quote+"Send answer?[31m")
		require.Contains(t, text, quote+label+quote+"Choose now?[32m")
		require.Contains(t, text, quote+"Proceed?")
	}
	require.Contains(t, prompt, "Send answer as ")
	require.Len(t, showCard(t, id).Answers, 1)
}

type walkInput struct {
	run  func()
	line string
}

func (in *walkInput) Read(p []byte) (int, error) {
	if in.run == nil {
		return 0, io.EOF
	}
	in.run()
	in.run = nil
	return copy(p, in.line), nil
}

func TestDecisionWalkChangedWhileChoosing(t *testing.T) {
	for _, change := range []string{"answered", "withdrawn", "cancel"} {
		t.Run(change, func(t *testing.T) {
			decisionsFixture(t)
			_, id := raiseOnTicket(t, "Review?", "--answerer", "other")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			app.jsonOutput = false
			cmd := newDecisionsCmd()
			cmd.SetContext(ctx)
			cmd.SetArgs([]string{"show", id, "--as", testFounder})
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetIn(&walkInput{line: "1\ny\n", run: func() {
				switch change {
				case "answered":
					mustDecisions(t, "y\n", "answer", id, "--as", "other", "--option", "decline")
				case "withdrawn":
					mustDecisions(t, "", "withdraw", id, "--as", testAsker, "--reason-code", "no_longer_needed")
				case "cancel":
					cancel()
				}
			}})
			require.NoError(t, cmd.Execute())
			answers := showCard(t, id).Answers
			if change == "answered" {
				require.Len(t, answers, 1)
				require.Contains(t, out.String(), "answered elsewhere")
			} else {
				require.Empty(t, answers)
			}
		})
	}
}

func TestDecisionWalkFreeText(t *testing.T) {
	decisionsFixture(t)
	raised := mustDecisions(t, "", "raise", "TEST-1", "--as", testAsker, "--to", testFounder, "--question", "Name?")
	short := strings.Fields(raised)[1]
	mustDecisions(t, "North\ny\n", "show", short, "--as", testFounder)
	require.Equal(t, "North", showCard(t, short).Answers[0].Note)
}

func TestDirectAnswerStillAllowsAnotherAnswerer(t *testing.T) {
	decisionsFixture(t)
	_, id := raiseOnTicket(t, "Review?", "--answerer", "other")
	mustDecisions(t, "y\n", "answer", id, "--as", testFounder, "--option", "approve")
	mustDecisions(t, "y\n", "answer", id, "--as", "other", "--option", "decline")
	require.Len(t, showCard(t, id).Answers, 2)
}

func TestDecisionWalkOpenedLink(t *testing.T) {
	decisionsFixture(t)
	_, id := raiseOnTicket(t, "Review?", "--link-open", "review=https://example.org/a")
	mustDecisions(t, "1\nn\ny\n", "show", id, "--as", testFounder)
	require.Empty(t, showCard(t, id).Answers)
	_, prompt, err := runDecisions(t, "1\ny\ny\n", "show", id, "--as", testFounder)
	require.NoError(t, err)
	require.Contains(t, prompt, "Opened links: [0]")
	require.Len(t, showCard(t, id).Answers, 1)
}

func TestDecisionWalkLiteralIDAndOptionalInput(t *testing.T) {
	decisionsFixture(t)
	_, id := raiseOnTicket(t, "Review?", "--option", "q=Quick", "--input", "q=text")
	out, prompt, err := runDecisions(t, "id:q\n-\ny\n", "show", id, "--as", testFounder)
	require.NoError(t, err)
	require.Contains(t, prompt, "optional")
	require.NotContains(t, out, "add --input-value")
	answers := showCard(t, id).Answers
	require.Len(t, answers, 1)
	require.Equal(t, "q", answers[0].Option)
	require.Nil(t, answers[0].InputValue)
}

type interruptFirstReceipt struct {
	service.DecisionStore
	writes    int
	interrupt bool
}

func (s *interruptFirstReceipt) WriteDecision(ctx context.Context, w service.DecisionWrite) (service.DecisionWriteResult, error) {
	res, err := s.DecisionStore.WriteDecision(ctx, w)
	s.writes++
	s.interrupt = s.writes == 1 && err == nil
	return res, err
}

func (s *interruptFirstReceipt) LoadDecision(ctx context.Context, id string) (service.DecisionRecord, error) {
	if s.interrupt {
		s.interrupt = false
		return service.DecisionRecord{}, context.Canceled
	}
	return s.DecisionStore.LoadDecision(ctx, id)
}

func TestDecisionWalkContinuesAfterChangeOrSavedReceipt(t *testing.T) {
	for _, mode := range []string{"conflict", "saved"} {
		t.Run(mode, func(t *testing.T) {
			decisionsFixture(t)
			raiseOnTicket(t, "First?", "--answerer", "other")
			raiseOnTicket(t, "Second?", "--answerer", "other")
			var listed decisionListJSON
			require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", "list", "--as", testFounder, "--json")), &listed))
			require.Len(t, listed.Items, 2)
			a, b := listed.Items[0].ID, listed.Items[1].ID
			cmd := &cobra.Command{}
			cmd.SetContext(t.Context())
			var out, prompt bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&prompt)
			cmd.SetIn(&walkInput{line: "1\ny\n2\ny\n", run: func() {
				if mode == "conflict" {
					mustDecisions(t, "y\n", "answer", a, "--as", "other", "--option", "decline")
				}
			}})
			var store service.DecisionStore = service.NewSQLiteDecisionStore(app.store)
			if mode == "saved" {
				store = &interruptFirstReceipt{DecisionStore: store}
			}
			svc, err := service.NewDecisionService(store, service.DecisionConfig{Now: app.decisionEnv.now})
			require.NoError(t, err)
			r := decisionRun{cmd: cmd, svc: svc, env: *app.decisionEnv, who: testFounder}
			require.NoError(t, r.list(t.Context(), decisionListOpts{}))
			require.Equal(t, 2, strings.Count(prompt.String(), "Option number or id"))
			first, second := showCard(t, a).Answers, showCard(t, b).Answers
			require.Len(t, first, 1)
			require.Len(t, second, 1)
			require.Equal(t, testFounder, second[0].Decider.ID)
			require.Equal(t, "decline", second[0].Option)
			if mode == "conflict" {
				require.Equal(t, "other", first[0].Decider.ID)
				require.Contains(t, out.String(), "answered elsewhere")
				require.Contains(t, out.String(), "answered 1, skipped 1")
			} else {
				require.Equal(t, testFounder, first[0].Decider.ID)
				require.Contains(t, out.String(), "Answer saved (event "+format.EventID(first[0].ID))
				require.Contains(t, out.String(), "answered 2, skipped 0")
			}
		})
	}
}
