// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestLegacyReadOnlyList(t *testing.T) {
	decisionsFixture(t)
	app.decisionEnv.now = func() time.Time { return decisionTestNow }
	addLegacyComment(t, "l1", "TEST-1", "writer", "reader", "DECISION NEEDED: ship?", decisionTestNow.Add(-time.Hour))
	addLegacyComment(t, "l2", "TEST-1", "writer", "other", "DECISION NEEDED: private?", decisionTestNow.Add(-time.Hour))
	out := mustDecisions(t, "", "list", "--legacy", "--as", "reader")
	require.Contains(t, out, "mtix comment TEST-1 --to writer")
	require.NotContains(t, out, "private?")
	var page decisionListJSON
	require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", "list", "--legacy", "--as", "reader", "--json")), &page))
	require.Empty(t, page.Items)
	require.Len(t, page.Legacy, 1)
	require.Equal(t, 1, page.Count)
	_, _, err := runDecisions(t, "", "list", "--legacy", "--state", "open")
	require.Error(t, err)
	addLegacyComment(t, "reply", "TEST-1", "reader", "writer", "yes", decisionTestNow)
	require.Equal(t, "0\n", mustDecisions(t, "", "list", "--legacy", "--as", "reader", "--count"))
}
func TestPossiblePlainReplyNeverAnswers(t *testing.T) {
	decisionsFixture(t)
	useDecisionEnv(t, false)
	id, _ := raiseOnTicket(t, "Proceed?")
	_, err := app.store.WriteDB().ExecContext(t.Context(), "UPDATE sync_events SET wall_clock_ts=? WHERE event_id=?", decisionTestNow.UnixMilli(), id)
	require.NoError(t, err)
	addLegacyComment(t, "before", "TEST-1", testFounder, testAsker, "early", decisionTestNow.Add(-time.Second))
	addLegacyComment(t, "wrong", "TEST-1", "other", testAsker, "later", decisionTestNow.Add(time.Second))
	require.NotContains(t, mustDecisions(t, "", "show", id, "--json"), "possible_plain_reply_at")
	addLegacyComment(t, "late", "TEST-1", testFounder, testAsker, "later", decisionTestNow.Add(time.Minute))
	out := mustDecisions(t, "", "show", id)
	require.Contains(t, out, "possible plain reply from the addressee at")
	require.Contains(t, mustDecisions(t, "", "show", id, "--json"), "possible_plain_reply_at")
	require.Equal(t, "open", showCard(t, id).State)
}
