// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// MTIX-219.9 acceptance 1: every subcommand has --json coverage in one table.
// The assertion is the same for all: stdout is exactly one JSON document that
// names its schema (a prompt or a warning never shares stdout with it).

// decisionJSONCase is one subcommand run with --json.
type decisionJSONCase struct {
	name       string
	stdin      string
	args       func(short string) []string
	wantSchema string
	wantField  string // a key that must be present in the document
}

func TestDecisionsJSON_EverySubcommand_PrintsOneSchemaDocument(t *testing.T) {
	cases := []decisionJSONCase{
		{"list", "", func(string) []string { return []string{"list", "--as", testFounder} }, "mtix.decision-list/1", "items"},
		{"list count", "", func(string) []string { return []string{"list", "--as", testFounder, "--count"} }, "", "count"},
		{"show", "", func(s string) []string { return []string{"show", s, "--as", testFounder} }, "mtix.decision/1", "timeline"},
		{"raise", "", func(string) []string {
			return []string{"raise", "TEST-1", "--as", testAsker, "--to", testFounder, "--question", "Again?", "--option", `a="A"`}
		}, "mtix.decision-result/1", "short_id"},
		{"answer at a terminal", "y\n", func(s string) []string { return []string{"answer", s, "--as", testFounder, "--option", "approve"} },
			"mtix.decision-result/1", "event_id"},
		{"outcome applied", "", func(s string) []string { return []string{"outcome", s, "--as", testAsker, "--applied"} },
			"mtix.decision-result/1", "state"},
		{"withdraw", "", func(s string) []string {
			return []string{"withdraw", s, "--as", testAsker, "--reason-code", "no_longer_needed"}
		},
			"mtix.decision-result/1", "idempotent"},
		{"ack-closed", "", func(s string) []string { return []string{"ack-closed", s, "--as", testFounder} }, "mtix.decision-ack/1", "kind"},
		{"ack-attention", "", func(s string) []string { return []string{"ack-attention", s, "--as", testFounder} }, "mtix.decision-ack/1", "kind"},
		{"set-aside", "", func(s string) []string { return []string{"set-aside", s, "--as", testFounder} }, "mtix.decision-ack/1", "kind"},
		{"reindex", "", func(string) []string { return []string{"reindex"} }, "mtix.decision-reindex/1", "reindexed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decisionsFixture(t)
			id, short := raiseOnTicket(t, "Merge the run?")
			flag := prepareDecisionAck(t, tc.name, id)
			if strings.HasPrefix(tc.name, "outcome") {
				mustDecisions(t, "y\n", "answer", short, "--as", testFounder, "--option", "approve")
			}
			out, _, err := runDecisions(t, tc.stdin, append(tc.args(short), "--json")...)
			require.NoError(t, err)
			var doc map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(out), &doc), "stdout must be one JSON document, got %q", out)
			assert.Contains(t, doc, tc.wantField)
			if flag != "" {
				var ack decisionAckJSON
				require.NoError(t, json.Unmarshal([]byte(out), &ack))
				require.Equal(t, id, ack.ID)
				require.Equal(t, strings.TrimPrefix(tc.name, "ack-"), ack.Kind)
				require.Equal(t, testFounder, ack.By)
				require.NotContains(t, showCard(t, id).ViewFlags, flag)
			}
			if tc.wantSchema != "" {
				var schema string
				require.NoError(t, json.Unmarshal(doc["schema"], &schema))
				assert.Equal(t, tc.wantSchema, schema)
			}
		})
	}
}

func TestDecisionsJSON_AckAttention_RefusesACardThatNeedsNone(t *testing.T) {
	decisionsFixture(t)
	_, short := raiseOnTicket(t, "Attention?")
	_, _, err := runDecisions(t, "", "ack-attention", short, "--as", testFounder, "--json")
	require.Equal(t, service.DecisionInvalidInput, service.DecisionErrorCode(err))
}

// TestDecisionsOutcome_AnswerSelection pins how --answer and --resolve-conflict
// choose among several answers (ADR-008 section 2.4).
func TestDecisionsOutcome_AnswerSelection(t *testing.T) {
	cases := []struct {
		name     string
		extra    []string
		wantCode service.DecisionCode
		wantOK   bool
	}{
		{"no pinned answer among two", nil, service.DecisionInvalidInput, false},
		{"unknown answer prefix", []string{"--answer", "zzzz"}, service.DecisionInvalidInput, false},
		{"resolve and answer differ", []string{"--resolve-conflict", "A", "--answer", "B"}, service.DecisionInvalidInput, false},
		{"resolve the first answer", []string{"--resolve-conflict", "A"}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decisionsFixture(t)
			_, short := raiseOnTicket(t, "Two answers?", "--answerer", "deputy")
			mustDecisions(t, "y\n", "answer", short, "--as", testFounder, "--option", "approve")
			mustDecisions(t, "y\n", "answer", short, "--as", "deputy", "--option", "decline")
			card := showCard(t, short)
			require.Len(t, card.Answers, 2)
			ids := map[string]string{"A": card.Answers[0].ID, "B": card.Answers[1].ID}
			extra := make([]string, 0, len(tc.extra))
			for _, e := range tc.extra {
				if id, ok := ids[e]; ok {
					e = id
				}
				extra = append(extra, e)
			}
			args := append([]string{"outcome", short, "--as", testAsker, "--applied"}, extra...)
			_, _, err := runDecisions(t, "", args...)
			if tc.wantOK {
				require.NoError(t, err)
				assert.Equal(t, "applied", showCard(t, short).State)
				return
			}
			require.Equal(t, tc.wantCode, service.DecisionErrorCode(err), "%v", err)
		})
	}
}

// TestDecisionsWithdraw_AnsweredElsewhere pins the --answered-elsewhere flags.
func TestDecisionsWithdraw_AnsweredElsewhere(t *testing.T) {
	cases := []struct {
		name     string
		extra    []string
		wantCode service.DecisionCode
	}{
		{"channel and decider missing", []string{"--answered-elsewhere"}, service.DecisionInvalidInput},
		{"channel only", []string{"--answered-elsewhere", "--elsewhere-channel", "chat"}, service.DecisionInvalidInput},
		{"complete", []string{"--answered-elsewhere", "--elsewhere-channel", "chat", "--elsewhere-decider", "user"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decisionsFixture(t)
			_, short := raiseOnTicket(t, "Asked in chat?")
			args := append([]string{"withdraw", short, "--as", testAsker, "--reason-code", "answered_elsewhere"}, tc.extra...)
			_, _, err := runDecisions(t, "", args...)
			if tc.wantCode == "" {
				require.NoError(t, err)
				assert.Equal(t, "withdrawn", showCard(t, short).State)
				return
			}
			require.Equal(t, tc.wantCode, service.DecisionErrorCode(err), "%v", err)
		})
	}
}

func prepareDecisionAck(t *testing.T, name, id string) string {
	t.Helper()
	var flag string
	switch name {
	case "ack-closed":
		mustDecisions(t, "", "withdraw", id, "--as", testAsker, "--reason-code", "no_longer_needed")
		flag = "closed_without_your_answer"
	case "ack-attention":
		appendConflictingDecisionKey(t, id)
		flag = "needs_attention"
	default:
		return ""
	}
	require.Contains(t, showCard(t, id).ViewFlags, flag)
	return flag
}

// A second checkout can supply a different answer under the same request key.
func appendConflictingDecisionKey(t *testing.T, id string) {
	t.Helper()
	mustDecisions(t, "y\n", "answer", id, "--as", testFounder, "--option", "approve")
	svc, err := service.NewDecisionService(service.NewSQLiteDecisionStore(app.store), service.DecisionConfig{Now: app.decisionEnv.now})
	require.NoError(t, err)
	v, err := svc.Show(t.Context(), id, testFounder)
	require.NoError(t, err)
	require.Len(t, v.Events, 2)
	p := v.Events[1].Payload
	require.NotNil(t, p.DecisionAnswer)
	p.Option = "decline"
	raw, err := json.Marshal(p)
	require.NoError(t, err)
	_, err = app.store.WriteDecisionComment(t.Context(), sqlite.DecisionCommentWrite{
		Target: id, Author: testFounder, To: testAsker, RequestSHA256: requestDigest(t, id),
		Build: func(sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			return sqlite.DecisionCommentBuilt{Payload: raw, Body: "Second answer"}, nil
		},
	})
	require.NoError(t, err)
}
