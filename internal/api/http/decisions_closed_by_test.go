// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

// MTIX-219.23: show and list copy closed_by, null included, and the ETag
// follows it even when the state stays the same.
func TestDecisionRESTClosedBy(t *testing.T) {
	author := "admin"
	v := fixtureView()
	api := &stubDecisionAPI{}
	s := newDecisionServer(t, "127.0.0.1", api)
	read := func(closedBy *service.DecisionClosedBy) (card map[string]any, etags [2]string) {
		v.ClosedBy = closedBy
		api.view, api.page = v, service.DecisionPage{Views: []service.DecisionView{v}}
		show := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions/" + decTestID})
		list := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions"})
		require.Equal(t, http.StatusOK, show.Code)
		require.Equal(t, http.StatusOK, list.Code)
		card = decodeMap(t, show)
		require.Contains(t, card, "closed_by")
		item := decodeMap(t, list)["items"].([]any)[0].(map[string]any)
		require.Equal(t, card["closed_by"], item["closed_by"])
		return card, [2]string{show.Header().Get("ETag"), list.Header().Get("ETag")}
	}
	card, _ := read(nil)
	require.Nil(t, card["closed_by"])

	v.Card.State, v.Card.InvalidReason = service.DecisionInvalid, "ticket_deleted"
	card, unknown := read(&service.DecisionClosedBy{How: "ticket_deleted", Status: "unknown", EventIDs: []string{}})
	require.Equal(t, map[string]any{"how": "ticket_deleted", "status": "unknown", "author": nil, "event_ids": []any{}}, card["closed_by"])
	card, known := read(&service.DecisionClosedBy{How: "ticket_deleted", Status: "known", Author: &author, EventIDs: []string{"d"}})
	require.Equal(t, map[string]any{"how": "ticket_deleted", "status": "known", "author": "admin", "event_ids": []any{"d"}}, card["closed_by"])
	_, more := read(&service.DecisionClosedBy{How: "ticket_deleted", Status: "known", Author: &author, EventIDs: []string{"d", "e"}})
	for i, name := range []string{"show", "list"} {
		require.NotEmpty(t, unknown[i], name)
		require.NotEqual(t, unknown[i], known[i], name)
		require.NotEqual(t, known[i], more[i], "%s: only the event ids changed", name)
	}
}
