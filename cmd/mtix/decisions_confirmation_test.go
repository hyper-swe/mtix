// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"database/sql"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

func TestConfirmExactPayload(t *testing.T) {
	decisionsFixture(t)
	cmd := &cobra.Command{}
	var prompt bytes.Buffer
	cmd.SetErr(&prompt)
	r := decisionRun{cmd: cmd, who: testFounder, env: currentDecisionEnv()}
	a := model.DecisionAnswer{InputValue: "value", Note: "visible\x1b[32m", OpenedLinks: []int{1, 3}}
	view := service.DecisionView{ShortID: "d-12345678", Asker: testAsker}
	cmd.SetIn(strings.NewReader("yes\n"))
	require.NoError(t, r.confirm(view, a))
	for _, label := range []string{"Option: none", "Input value: \"value\"", "Note: \"visible", "Opened links: [1 3]"} {
		require.Contains(t, prompt.String(), label)
	}
	require.Empty(t, terminalViolation(prompt.String()))
	require.NotContains(t, prompt.String(), "answer ''")
}

type failedPrompt struct{}

func (failedPrompt) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestConfirmIncomplete(t *testing.T) {
	decisionsFixture(t)
	for _, tc := range []struct {
		name string
		in   io.Reader
		out  io.Writer
	}{
		{"eof", strings.NewReader("yes"), io.Discard},
		{"read", io.MultiReader(strings.NewReader("y"), iotest.ErrReader(io.ErrUnexpectedEOF)), io.Discard},
		{"write", strings.NewReader("y\n"), failedPrompt{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			cmd.SetIn(tc.in)
			cmd.SetErr(tc.out)
			r := decisionRun{cmd: cmd, who: testFounder, env: currentDecisionEnv()}
			require.Error(t, r.confirm(service.DecisionView{}, model.DecisionAnswer{}))
		})
	}
}

func TestAnswerExactEventID(t *testing.T) {
	decisionsFixture(t)
	id, _ := raiseOnTicket(t, "Which?")
	for _, n := range []int{26, len(id) - 1} {
		out, prompt, err := runDecisions(t, "yes\n", "answer", id[:n], "--as", testFounder, "--option", "approve")
		require.Error(t, err)
		require.Empty(t, out)
		require.Empty(t, prompt)
	}
	mustDecisions(t, "yes\n", "answer", id, "--as", testFounder, "--option", "approve")
}

func TestAnswerStaleConfirmation(t *testing.T) {
	decisionsFixture(t)
	id, _ := raiseOnTicket(t, "Which?")
	// Hop runs after the service reload and validation, immediately before WriteDecision.
	changed := false
	svc, err := service.NewDecisionService(service.NewSQLiteDecisionStore(app.store), service.DecisionConfig{
		Now: time.Now, Hop: func(string) int64 {
			require.NoError(t, app.store.WithTx(t.Context(), func(tx *sql.Tx) error {
				_, err := tx.ExecContext(t.Context(), "UPDATE sync_events SET payload=replace(payload,'Merge it','Replace it') WHERE event_id=?", id)
				return err
			}))
			changed = true
			return 1
		},
	})
	require.NoError(t, err)
	cmd := &cobra.Command{}
	cmd.SetIn(strings.NewReader("yes\n"))
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	r := decisionRun{cmd: cmd, svc: svc, who: testFounder, env: currentDecisionEnv()}
	err = r.answer(t.Context(), id, decisionAnswerOpts{option: "approve"})
	require.True(t, changed)
	require.ErrorContains(t, err, "look again")
	require.Empty(t, showCard(t, id).Answers)
}

func TestAnswerRetryStoredValue(t *testing.T) {
	decisionsFixture(t)
	id, _ := raiseOnTicket(t, "Which?", "--input", "approve=text:required")
	send := func(option, value, note string) string {
		return mustDecisions(t, "y\n", "answer", id, "--as", testFounder, "--request-key", "one",
			"--option", option, "--input-value", value, "--note", note)
	}
	send("approve", "first", "original")
	card := showCard(t, id)
	require.Len(t, card.Answers, 1)
	for _, tc := range []struct{ option, value, note string }{
		{"approve", "first", "original"}, {"decline", "", "original"},
		{"approve", "second", "original"}, {"approve", "first", "another"},
	} {
		out := send(tc.option, tc.value, tc.note)
		for _, want := range []string{card.Answers[0].ID, "approve", "first", "original", "nothing new"} {
			require.Contains(t, out, want)
		}
		require.NotContains(t, out, "the same answer")
		if tc.option == "approve" && tc.value == "first" && tc.note == "original" {
			require.Contains(t, out, "Already answered (idempotent)")
		} else {
			require.Contains(t, out, "differs")
			require.Contains(t, out, "new request key")
			require.NotContains(t, out, "Already answered (idempotent)")
		}
		require.Len(t, showCard(t, id).Answers, 1)
	}
}

func TestDecisionJSONRefusals(t *testing.T) {
	decisionsFixture(t)
	const id = "01941f29-7c00-7000-8000-000000000004"
	const other = "01941f29-7c00-7000-8000-000000000029"
	seedFixedDecision(t, "TEST-1", id, "", 1735689600000, 11)
	seedFixedDecision(t, "TEST-1", other, "", 1735689600000, 12)
	require.Equal(t, id[:8], other[:8])
	mustDecisions(t, "y\n", "answer", id, "--as", testFounder, "--option", "approve")
	for _, tc := range []struct {
		name, ref, who, option, input, flag string
		code                                service.DecisionCode
		message                             string
	}{
		{"channel", id, testFounder, "approve", "y\n", "--yes", service.DecisionUserChannel, "--yes sends an agent answer"},
		{"identity", id, "cli", "approve", "y\n", "", service.DecisionIdentityRequired, "not an identity"},
		{"self", id, testAsker, "approve", "y\n", "", service.DecisionSelfAnswer, "cannot answer its own decision"},
		{"authority", id, "user-2", "approve", "y\n", "", service.DecisionNotAnAnswerer, "not the addressee"},
		{"state", id, testFounder, "decline", "y\n", "", service.DecisionConflict, "already answered this decision differently"},
		{"content", other, testFounder, "absent", "y\n", "", service.DecisionInvalidInput, "validate decision answer"},
		{"flag", id, testFounder, "approve", "y\n", "--unknown-option", "", "unknown flag: --unknown-option"},
		{"decline", id, testFounder, "approve", "n\n", "", "", "confirmation declined"},
		{"ambiguity", id[:8], testFounder, "", "", "", service.DecisionAmbiguousID, "ambiguous; candidates:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"answer", tc.ref, "--json", "--as", tc.who, "--option", tc.option}
			if tc.name == "ambiguity" {
				args = []string{"show", tc.ref, "--json"}
			}
			if tc.flag != "" {
				args = append(args, tc.flag)
			}
			out, _, err := runDecisions(t, tc.input, args...)
			require.Error(t, err)
			require.Empty(t, out)
			require.Equal(t, 1, exitCodeForError(err))
			var stderr bytes.Buffer
			printFinalError(&stderr, err)
			require.Contains(t, stderr.String(), "error:")
			require.Empty(t, terminalViolation(stderr.String()))
			require.Contains(t, stderr.String(), tc.message)
			if tc.name == "decline" {
				require.ErrorIs(t, err, errDecisionDeclined)
			} else if tc.code != "" {
				require.Equal(t, tc.code, service.DecisionErrorCode(err))
				require.Contains(t, stderr.String(), string(tc.code))
			} else {
				require.ErrorContains(t, err, tc.message)
			}
		})
	}
}

func TestDecisionStorageExitCodes(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code int
	}{{"disk mapping only", model.ErrDiskFull, 3}, {"corruption mapping only", model.ErrCorrupted, 4}} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.code, exitCodeForError(fmt.Errorf("write: %w", tc.err)))
		})
	}
}

func TestConfirmRedirectedPrompt(t *testing.T) {
	decisionsFixture(t)
	id, _ := raiseOnTicket(t, "Which?")
	app.decisionEnv.promptTTY = func(io.Writer) bool { return false }
	out, prompt, err := runDecisions(t, "yes\n", "answer", id, "--as", testFounder, "--option", "approve")
	require.Error(t, err)
	require.Empty(t, out)
	require.Empty(t, prompt)
	require.Empty(t, showCard(t, id).Answers)
}

func TestAnswerAmbiguousCompleteShortID(t *testing.T) {
	decisionsFixture(t)
	a, short := raiseOnTicket(t, "First?")
	b, _ := raiseOnTicket(t, "Second?")
	// Force a duplicate stored display label, keeping the two real event ids.
	require.NoError(t, app.store.WithTx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), "UPDATE decision_index SET short_id=? WHERE decision_id=?", short, b)
		return err
	}))
	out, prompt, err := runDecisions(t, "yes\n", "answer", short, "--as", testFounder, "--option", "approve")
	require.Equal(t, service.DecisionAmbiguousID, service.DecisionErrorCode(err))
	require.Empty(t, out)
	require.Empty(t, prompt)
	for _, id := range []string{a, b} {
		require.ErrorContains(t, err, id)
		require.Empty(t, showCard(t, id).Answers)
	}
	mustDecisions(t, "yes\n", "answer", a, "--as", testFounder, "--option", "approve")
	require.Empty(t, showCard(t, b).Answers)
	mustDecisions(t, "yes\n", "answer", b, "--as", testFounder, "--option", "decline")
	require.Equal(t, "approve", showCard(t, a).Answers[0].Option)
	require.Equal(t, "decline", showCard(t, b).Answers[0].Option)
}

func TestAnswerFreshKeyDuplicate(t *testing.T) {
	decisionsFixture(t)
	id, _ := raiseOnTicket(t, "Which?", "--input", "approve=text:required",
		"--link-open", "review=https://example.org/a", "--link-open", "pr=https://example.org/b")
	send := func(value, note, links string) string {
		return mustDecisions(t, "yes\n", "answer", id, "--as", testFounder, "--option", "approve",
			"--input-value", value, "--note", note, "--opened-link", links)
	}
	send("value", "original", "0,1")
	for _, out := range []string{send(" value ", " original ", "0,1"), send("value", "original", "1,0")} {
		require.Contains(t, out, "Already answered (idempotent)")
		require.NotContains(t, out, "differs")
		require.NotContains(t, out, "Request key already used")
	}
	require.Len(t, showCard(t, id).Answers, 1)
}
