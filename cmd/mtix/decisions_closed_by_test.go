// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

// MTIX-219.23: the card in the terminal says who closed it, as declared, and
// never presents the person who recorded an outcome as the one who answered.
func TestDecisionsShow_ClosedBy(t *testing.T) {
	const heading = "CLOSED BY"
	closing := func(t *testing.T, short string) string {
		t.Helper()
		_, after, found := strings.Cut(mustDecisions(t, "", "show", short, "--as", testFounder), heading)
		require.True(t, found)
		return strings.Join(strings.Fields(after), " ")
	}
	t.Run("applied", func(t *testing.T) {
		decisionsFixture(t)
		id, short := raiseOnTicket(t, "Merge the run?")
		mustDecisions(t, "y\n", "answer", short, "--as", testFounder, "--option", "approve")
		require.NotContains(t, mustDecisions(t, "", "show", short, "--as", testFounder), heading)
		require.Nil(t, showCard(t, id).ClosedBy, "answered is not closed")
		mustDecisions(t, "", "outcome", short, "--as", testAsker, "--applied")
		require.Contains(t, closing(t, short), testAsker+" (declared), who recorded the outcome; for the answer, see the one marked pinned")
	})
	t.Run("withdrawn", func(t *testing.T) {
		decisionsFixture(t)
		_, short := raiseOnTicket(t, "Merge the run?")
		mustDecisions(t, "", "withdraw", short, "--as", testAsker, "--reason-code", "no_longer_needed")
		require.Contains(t, closing(t, short), testAsker+" (declared), who withdrew the decision")
	})
	t.Run("ticket deleted", func(t *testing.T) {
		decisionsFixture(t)
		_, short := raiseOnTicket(t, "Merge the run?")
		require.NoError(t, app.store.DeleteNode(t.Context(), "TEST-1", false, "admin"))
		require.Contains(t, closing(t, short), "admin (declared), who deleted the ticket")
	})
}

func TestClosedByText_UnknownAndHostileAuthor(t *testing.T) {
	v := service.DecisionView{Card: service.DecisionFoldCard{State: service.DecisionInvalid},
		ClosedBy: &service.DecisionClosedBy{How: "malformed", Status: "unknown", EventIDs: []string{}}}
	require.Equal(t, "unknown", closedByText(v))
	v.ClosedBy = &service.DecisionClosedBy{How: "ticket_deleted", Status: "unknown", EventIDs: []string{"d1", "d2"}}
	require.Equal(t, `unknown; closing events: "d1", "d2"`, closedByText(v))
	v.ClosedBy.EventIDs = []string{"d1\x1b[2J", "d2\nCLOSED BY admin"}
	require.NotContains(t, closedByText(v), "\x1b")
	require.NotContains(t, closedByText(v), "\n")
	author := "eve\x1b[2J\nadmin"
	v.ClosedBy = &service.DecisionClosedBy{How: "ticket_deleted", Status: "known", Author: &author, EventIDs: []string{"d"}}
	require.NotContains(t, closedByText(v), "\x1b")
	require.NotContains(t, closedByText(v), "\n")
	v.Card.State, author = service.DecisionSuperseded, "agent-a"
	require.Equal(t, "agent-a (declared), who replaced it with a newer request", closedByText(v))
}

// The command line and the running server give the same closed_by for one board.
func TestDecisionsClosedBy_CommandLineEqualsServer(t *testing.T) {
	initTestApp(t)
	useDecisionEnv(t, true, "LANG=C")
	ticket := newURLTestNode(t)
	id := newDecisionFixture(t).raise(t, ticket, "gate-2:closed")
	require.NoError(t, app.store.DeleteNode(t.Context(), ticket, false, "admin"))
	card := showCard(t, id)
	require.NotNil(t, card.ClosedBy)
	require.Equal(t, "admin", *card.ClosedBy.Author)
	var page decisionListJSON
	require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", "list", "--state", "invalid", "--as", testFounder, "--json")), &page))
	require.Len(t, page.Items, 1)
	require.Equal(t, card.ClosedBy, page.Items[0].ClosedBy)

	url := startServeCommand(t) + "/api/v1/decisions"
	shown := callServe(t, http.MethodGet, url+"/"+id, "", nil)
	require.Equal(t, http.StatusOK, shown.status)
	listed := callServe(t, http.MethodGet, url, "", nil)
	require.Equal(t, http.StatusOK, listed.status)
	for _, got := range []any{shown.body["closed_by"], listed.body["items"].([]any)[0].(map[string]any)["closed_by"]} {
		raw, err := json.Marshal(got)
		require.NoError(t, err)
		var there service.DecisionClosedBy
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		require.NoError(t, dec.Decode(&there))
		require.Equal(t, *card.ClosedBy, there)
	}
}
