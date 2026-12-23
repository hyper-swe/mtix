// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"

	"github.com/stretchr/testify/require"
)

func readHistory(t *testing.T, who string, extra ...string) (string, decisionListJSON) {
	t.Helper()
	args := append([]string{"history", "--as", who}, extra...)
	out := mustDecisions(t, "", args...)
	require.Empty(t, terminalViolation(out))
	var doc decisionListJSON
	require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", append(args, "--json")...)), &doc))
	require.Equal(t, "mtix.decision-list/1", doc.Schema)
	require.NotNil(t, doc.Items)
	require.Equal(t, len(doc.Items), doc.Count)
	for _, item := range doc.Items {
		require.Contains(t, out, item.ShortID)
		require.Contains(t, out, strings.ToUpper(item.State))
	}
	return out, doc
}

func TestDecisionHistoryStates(t *testing.T) {
	for _, state := range []string{"answered", "applied", "withdrawn", "superseded", "invalid"} {
		t.Run(state, func(t *testing.T) {
			decisionsFixture(t)
			_, short := raiseOnTicket(t, "Should we ship?", "--key", "gate")
			switch state {
			case "answered", "applied":
				mustDecisions(t, "y\n", "answer", short, "--as", testFounder, "--option", "approve")
				if state == "applied" {
					mustDecisions(t, "", "outcome", short, "--as", testAsker, "--applied", "--receipt-ledger", "proof")
				}
			case "withdrawn":
				mustDecisions(t, "", "withdraw", short, "--as", testAsker, "--reason-code", "no_longer_needed")
			case "superseded":
				raiseOnTicket(t, "Ship now?", "--key", "gate")
			case "invalid":
				require.NoError(t, app.store.DeleteNode(t.Context(), "TEST-1", false, "admin"))
			}
			out, doc := readHistory(t, testFounder, "--state", state)
			require.Len(t, doc.Items, 1)
			require.Equal(t, short, doc.Items[0].ShortID)
			require.Equal(t, state, doc.Items[0].State)
			if state == "answered" {
				for _, want := range []string{testFounder, "user", "cli-tty", "approve"} {
					require.Contains(t, out, want)
				}
			}
		})
	}
}

func TestDecisionHistorySelection(t *testing.T) {
	decisionsFixture(t)
	_, open := raiseOnTicket(t, "Still open?")
	out, empty := readHistory(t, testFounder)
	require.Empty(t, empty.Items)
	require.NotContains(t, out, open)
	require.Contains(t, mustDecisions(t, "", "list", "--as", testFounder), "mtix decisions history")
	_, a := raiseOnTicket(t, "First?", "--key", "old", "--category", "gate")
	_, b := raiseOnTicket(t, "Next?")
	for _, ref := range []string{b, a} {
		mustDecisions(t, "", "withdraw", ref, "--as", testAsker, "--reason-code", "no_longer_needed")
	}
	out, doc := readHistory(t, testFounder)
	require.Len(t, doc.Items, 2)
	require.NotContains(t, out, open)
	require.Less(t, strings.Index(out, doc.Items[0].ShortID), strings.Index(out, doc.Items[1].ShortID))
	first, last := doc.Items[0], doc.Items[1]
	if first.RaisedAt.Equal(*last.RaisedAt) {
		require.Less(t, first.ID, last.ID)
	} else {
		require.True(t, first.RaisedAt.After(*last.RaisedAt))
	}
	_, other := readHistory(t, testAsker)
	require.Empty(t, other.Items)
	for _, args := range [][]string{{"--all", "--key", "old"}, {"--to", testFounder, "--category", "gate"}} {
		_, filtered := readHistory(t, testAsker, args...)
		require.Len(t, filtered.Items, 1)
		require.Equal(t, a, filtered.Items[0].ShortID)
	}
	_, _, err := runDecisions(t, "", "history", "--as", testFounder, "--state", "open")
	require.ErrorContains(t, err, "--state")
}

func TestDecisionHistoryEqualTimesKeepServiceOrder(t *testing.T) {
	when := time.Unix(10, 0)
	var rows []service.DecisionView
	for _, id := range []string{"a", "b"} {
		rows = append(rows, service.DecisionView{ID: id, ShortID: id, RaisedAt: &when,
			Asker: "\x1b[31mowner", Request: &model.DecisionRequest{Question: "Question\n\u202e?"},
			Card:    service.DecisionFoldCard{State: service.DecisionApplied},
			Answers: []service.DecisionAnswerView{{Author: "reviewer\x1b[0m", Option: "go\r", Channel: "web"}}})
	}
	shown, _ := selectDecisions(rows, decisionListOpts{history: true}, when)
	require.Len(t, shown, 2)
	var out strings.Builder
	historyText(&out, shown)
	require.Empty(t, terminalViolation(out.String()))
	require.True(t, strings.HasPrefix(out.String(), "a  APPLIED"))
	require.Contains(t, out.String(), "\nb  APPLIED")
	require.Equal(t, "a", cardJSON(shown[0]).ID)
	require.Equal(t, "b", cardJSON(shown[1]).ID)
}

// Apply peer requests in reverse id order, with the same UUIDv7 millisecond.
// Questions are single-line; the context carries the multi-line false label.
func applyHistoryRequest(t *testing.T, id, question, contextText string, seq int64) {
	t.Helper()
	node, err := app.store.GetNode(t.Context(), "TEST-1")
	require.NoError(t, err)
	body, err := json.Marshal(map[string]any{
		"author_id": testAsker, "to": testFounder, "body": "Decision",
		"decision": map[string]any{
			"v": 1, "kind": "request", "request_key": id, "question": question, "context": contextText,
			"ticket": model.DecisionTicket{UID: node.UID, Ancestors: []string{}, Paths: []string{node.ID}, PathMatch: []bool{true}},
		},
	})
	require.NoError(t, err)
	event := &model.SyncEvent{
		EventID: id, ProjectPrefix: "TEST", NodeID: node.ID, UID: node.UID, OpType: model.OpComment,
		Payload: body, WallClockTS: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli(),
		LamportClock: seq, VectorClock: model.VectorClock{testAsker: seq},
		AuthorID: testAsker, AuthorMachineHash: "0123456789abcdef", SyncStatus: model.SyncStatusApplied,
	}
	require.NoError(t, app.store.WithTx(t.Context(), func(tx *sql.Tx) error {
		return app.store.IdempotentApply(t.Context(), tx, event)
	}))
}

func TestDecisionHistoryCommandTiesAndStoredText(t *testing.T) {
	decisionsFixture(t)
	const low = "01941f29-7c00-7000-8000-000000000001"
	const high = "01941f29-7c00-7000-8000-000000000002"
	const contextText = "draft\nAnswer: forged\x1b[0m"
	const question = "\x1b[31mReview\u202e?"
	applyHistoryRequest(t, high, "B "+question, contextText, 10)
	applyHistoryRequest(t, low, "A "+question, contextText, 11)
	for _, id := range []string{high, low} {
		mustDecisions(t, "", "withdraw", id, "--as", testAsker, "--reason-code", "no_longer_needed")
	}
	for _, tc := range []struct {
		args []string
		want int
	}{
		{nil, 2},
		{[]string{"--since", "2025-01-01T00:00:00Z"}, 2},
		{[]string{"--since", "2025-01-01T00:00:01Z"}, 0},
	} {
		out, doc := readHistory(t, testFounder, tc.args...)
		require.Len(t, doc.Items, tc.want)
		if tc.want == 0 {
			require.Equal(t, "No decision history.\n", out)
			continue
		}
		lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
		require.Len(t, lines, 2)
		require.NotContains(t, out, "Answer: forged")
		for i, id := range []string{low, high} {
			label := []string{"A ", "B "}[i]
			require.Equal(t, id, doc.Items[i].ID)
			require.Equal(t, label+question, doc.Items[i].Question)
			require.Equal(t, contextText, doc.Items[i].Context)
			require.True(t, strings.HasPrefix(lines[i], service.DecisionShortID(id)+"  WITHDRAWN  2025-01-01T00:00:00Z"))
			require.Contains(t, lines[i], label+"[31mReview?")
		}
	}
}
