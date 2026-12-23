// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/hyper-swe/mtix/internal/service"
	"github.com/stretchr/testify/require"
)

func TestDecisionsDeletedTicket(t *testing.T) {
	decisionsFixture(t)
	id, short := raiseOnTicket(t, "Merge the run?")
	// Leave a real answer for outcome to select before it checks the ticket.
	mustDecisions(t, "y\n", "answer", short, "--as", testFounder, "--option", "approve")
	require.NoError(t, app.store.DeleteNode(t.Context(), "TEST-1", false, "admin"))
	card := showCard(t, id)
	require.Equal(t, "invalid", card.State)
	require.NotNil(t, card.InvalidReason)
	require.Equal(t, "ticket_deleted", *card.InvalidReason)

	for _, args := range [][]string{
		{"answer", short, "--as", testFounder, "--option", "decline"},
		{"outcome", short, "--as", testAsker, "--refused", "--text", "Tests failed"},
		{"withdraw", short, "--as", testAsker, "--reason-code", "no_longer_needed"},
	} {
		t.Run(args[0], func(t *testing.T) {
			_, _, err := runDecisions(t, "y\n", args...)
			require.Equal(t, service.DecisionTicketDeletedCode, service.DecisionErrorCode(err), "%v", err)
			require.Equal(t, card.Timeline, showCard(t, id).Timeline)
		})
	}
	require.Contains(t, card.Flags, "ticket_deleted")
	require.NotContains(t, card.Flags, "ticket_matched_by_path")
}

func TestDecisionsDeletedTicketPathFlags(t *testing.T) {
	card := service.DecisionFoldCard{TicketDeleted: true, TicketMatchedByPath: true}
	require.ElementsMatch(t, []string{"ticket_deleted", "ticket_matched_by_path"}, foldFlagNames(card))
}

func TestServeCommand_Decisions_DeletedTicket(t *testing.T) {
	initTestApp(t)
	ticket := newURLTestNode(t)
	id := newDecisionFixture(t).raise(t, ticket, "gate-2:read")
	require.NoError(t, app.store.DeleteNode(t.Context(), ticket, false, "admin"))
	list := startServeCommand(t) + "/api/v1/decisions"
	show := callServe(t, http.MethodGet, list+"/"+id, "", nil)
	require.Equal(t, http.StatusOK, show.status, show.body)
	page := callServe(t, http.MethodGet, list+"?state=invalid", "", nil)
	require.Equal(t, http.StatusOK, page.status, page.body)
	items, _ := page.body["items"].([]any)
	require.Len(t, items, 1)
	item, _ := items[0].(map[string]any)
	for _, card := range []map[string]any{show.body, item} {
		require.Equal(t, id, card["id"])
		require.Equal(t, "invalid", card["state"])
		require.Equal(t, "ticket_deleted", card["invalid_reason"])
		require.Contains(t, card["flags"], "ticket_deleted")
	}
}

func TestDecisionReplayAfterTicketDelete(t *testing.T) {
	decisionsFixture(t)
	id, short := raiseOnTicket(t, "Proceed?")
	answer := func(key string) (decisionResultJSON, error) {
		out, _, err := runDecisions(t, "y\n", "answer", short, "--as", testFounder, "--option", "approve", "--request-key", key, "--json")
		var res decisionResultJSON
		if err == nil {
			require.NoError(t, json.Unmarshal([]byte(out), &res))
		}
		return res, err
	}
	first, err := answer("original")
	require.NoError(t, err)
	require.NotEmpty(t, first.EventID)
	require.False(t, first.Idempotent)
	require.NoError(t, app.store.DeleteNode(t.Context(), "TEST-1", false, "admin"))
	before := showCard(t, id)
	require.Equal(t, "invalid", before.State)
	again, err := answer("original")
	require.NoError(t, err)
	require.True(t, again.Idempotent)
	require.Equal(t, first.EventID, again.EventID)
	require.Equal(t, before.State, again.State)
	require.Equal(t, before.Timeline, showCard(t, id).Timeline)
	_, err = answer("fresh")
	require.Equal(t, service.DecisionTicketDeletedCode, service.DecisionErrorCode(err))
	require.Equal(t, before.Timeline, showCard(t, id).Timeline)
}
