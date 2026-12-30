// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
)

func TestWebStatusClaimThenDone(t *testing.T) {
	s := testServer(t)
	id := createTestNode(t, s, "Status menu", "TEST")
	check := func(status model.Status) {
		t.Helper()
		node, err := s.store.GetNode(t.Context(), id)
		require.NoError(t, err)
		require.Equal(t, status, node.Status)
		if status == model.StatusInProgress {
			require.Equal(t, "web-user", node.Assignee)
		}
	}
	post := func(action, body, agent string, want int) string {
		t.Helper()
		r := apiRequest(http.MethodPost, "/api/v1/nodes/"+id+"/"+action, body)
		if agent != "" {
			r.Header.Set("X-Agent-ID", agent)
		}
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		require.Equal(t, want, w.Code, w.Body.String())
		return w.Body.String()
	}
	check(model.StatusOpen)
	body := post("claim", `{"agent":"web-user"}`, "", http.StatusBadRequest)
	require.JSONEq(t, `{"error":{"code":"INVALID_INPUT","message":"X-Agent-ID header required for claim"}}`, body)
	check(model.StatusOpen)
	post("claim", "{}", "web-user", http.StatusOK)
	check(model.StatusInProgress)
	post("done", "{}", "web-user", http.StatusOK)
	check(model.StatusDone)
}

func TestWebStatusClaimRefusals(t *testing.T) {
	for _, tc := range []struct {
		status model.Status
		code   string
		reason string
	}{
		{model.StatusInProgress, "ALREADY_CLAIMED", "already claimed"},
		{model.StatusBlocked, "NODE_BLOCKED", "node blocked"},
		{model.StatusDone, "INVALID_TRANSITION", "invalid transition"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			s := testServer(t)
			id := createTestNode(t, s, "Status menu", "TEST")
			if tc.status == model.StatusBlocked {
				require.NoError(t, s.store.TransitionStatus(t.Context(), id, tc.status, "fixture", "writer"))
			} else {
				require.NoError(t, s.store.ClaimNode(t.Context(), id, "writer"))
				if tc.status == model.StatusDone {
					require.NoError(t, s.store.TransitionStatus(t.Context(), id, tc.status, "fixture", "writer"))
				}
			}
			r := apiRequest(http.MethodPost, "/api/v1/nodes/"+id+"/claim", "{}")
			r.Header.Set("X-Agent-ID", "web-user")
			w := httptest.NewRecorder()
			s.Router().ServeHTTP(w, r)
			require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
			var reply ErrorResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reply))
			require.Equal(t, tc.code, reply.Error.Code)
			require.Contains(t, reply.Error.Message, tc.reason)
			node, err := s.store.GetNode(t.Context(), id)
			require.NoError(t, err)
			require.Equal(t, tc.status, node.Status)
		})
	}
}
