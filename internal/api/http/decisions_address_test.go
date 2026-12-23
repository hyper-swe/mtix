// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

// TestDecisionRESTAddressShortIDGivesFullID_MTIX_219_69 pins what the page
// /decisions/<id> needs to lead a short id to the full one: the reference
// goes to the service unchanged and the card names its full id.
func TestDecisionRESTAddressShortIDGivesFullID_MTIX_219_69(t *testing.T) {
	for _, principal := range []string{"", "cookie", "frontend"} {
		t.Run("principal "+principal, func(t *testing.T) {
			api := &stubDecisionAPI{view: fixtureView()}
			s := newDecisionServer(t, "127.0.0.1", api)
			w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions/d-20544a5f", principal: principal})
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Equal(t, "d-20544a5f", api.ref)
			assert.Equal(t, decTestID, decodeMap(t, w)["id"])
		})
	}
}

// TestDecisionRESTAddressRefusals_MTIX_219_69 pins the two answers the page
// tells apart: 404 is not on this board, 409 names the candidates. Neither
// carries a card.
func TestDecisionRESTAddressRefusals_MTIX_219_69(t *testing.T) {
	const candidates = "decision id is ambiguous; candidates: d-a1111111, d-a2222222"
	for _, tc := range []struct {
		name, id, msg string
		code          service.DecisionCode
		status        int
	}{
		{"unknown", decTestID, "decision not found", service.DecisionNotFound, http.StatusNotFound},
		{"word of the page", "history", "decision not found", service.DecisionNotFound, http.StatusNotFound},
		{"malformed", "%25%20x", "decision not found", service.DecisionNotFound, http.StatusNotFound},
		{"ambiguous", "d-a", candidates, service.DecisionAmbiguousID, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &stubDecisionAPI{err: &service.DecisionError{Code: tc.code, Msg: tc.msg}}
			w := do(newDecisionServer(t, "127.0.0.1", api), decReq{method: http.MethodGet, path: "/api/v1/decisions/" + tc.id})
			require.Equal(t, tc.status, w.Code, w.Body.String())
			assert.Equal(t, string(tc.code), errCode(t, w))
			body := decodeMap(t, w)
			assert.Equal(t, tc.msg, body["error"].(map[string]any)["message"])
			assert.NotContains(t, body, "id")
			assert.Empty(t, w.Header().Get("ETag"))
		})
	}
}

// TestDecisionPageAddresses_MTIX_219_69 pins that the server answers a reload
// of every page address with the application itself, at that address, and
// reads no decision to do it.
func TestDecisionPageAddresses_MTIX_219_69(t *testing.T) {
	api := &stubDecisionAPI{view: fixtureView()}
	s := newDecisionServer(t, "127.0.0.1", api)
	root := do(s, decReq{method: http.MethodGet, path: "/"})
	if root.Code == http.StatusNotFound {
		t.Skip("built without the web interface")
	}
	for _, path := range []string{"/decisions", "/decisions/history", "/decisions/" + decTestID, "/decisions/d-20544a5f", "/decisions/no-such-id"} {
		t.Run(path, func(t *testing.T) {
			w := do(s, decReq{method: http.MethodGet, path: path})
			require.Equal(t, http.StatusOK, w.Code)
			assert.Empty(t, w.Header().Get("Location"))
			assert.Equal(t, root.Body.String(), w.Body.String())
			assert.Contains(t, w.Header().Get("Cache-Control"), "no-store")
			assert.Equal(t, "same-origin", w.Header().Get("Referrer-Policy"))
		})
	}
	assert.Empty(t, api.calls)
}
