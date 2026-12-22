// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

type route struct{ method, path, body string }

func mutationRoutes() []route {
	b := "/api/v1/decisions"
	id := "/" + decTestID
	return []route{
		{http.MethodPost, b, `{"request_key":"k"}`},
		{http.MethodPost, b + id + "/answers", `{"option":"yes","request_key":"k"}`},
		{http.MethodPost, b + id + "/outcomes", `{"request_key":"k"}`},
		{http.MethodPost, b + id + "/withdraw", `{"request_key":"k"}`},
		{http.MethodPost, b + id + "/ack-closed", ``},
		{http.MethodPost, b + id + "/ack-attention", ``},
		{http.MethodPost, b + id + "/set-aside", ``},
	}
}

func readRoutes() []route {
	return []route{{http.MethodGet, "/api/v1/decisions", ""}, {http.MethodGet, "/api/v1/decisions/" + decTestID, ""}}
}

// TestDecisionHostileNotLoopback: every decisions route, reads included, needs
// a loopback listen address AND a loopback TCP peer; nothing reaches the
// service. The network binds run with their bearer token, so the refusal is
// the decisions guard's own.
func TestDecisionHostileNotLoopback(t *testing.T) {
	for _, tc := range []struct{ name, bind, peer string }{
		{"remote peer", "127.0.0.1", "192.0.2.7:4000"},
		{"remote peer v6", "127.0.0.1", "[2001:db8::1]:4000"},
		{"wildcard bind", "0.0.0.0", "127.0.0.1:4000"},
		{"lan bind", "192.168.1.5", "127.0.0.1:4000"},
	} {
		api := &stubDecisionAPI{view: fixtureView()}
		s := newDecisionServer(t, tc.bind, api)
		for _, r := range append(mutationRoutes(), readRoutes()...) {
			w := do(s, decReq{method: r.method, path: r.path, body: r.body, origin: ownOrigin, principal: "cookie", peer: tc.peer})
			assert.Equal(t, http.StatusForbidden, w.Code, tc.name+" "+r.path)
			assert.Equal(t, "NOT_LOOPBACK", errCode(t, w), tc.name+" "+r.path)
		}
		assert.Empty(t, api.calls, tc.name)
	}
	// Forwarded headers do not change the peer.
	s := newDecisionServer(t, "127.0.0.1", &stubDecisionAPI{view: fixtureView()})
	for _, header := range []string{"X-Forwarded-For", "X-Real-IP"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/decisions", http.NoBody)
		req.Host, req.RemoteAddr = "127.0.0.1:"+decTestPort, "192.0.2.7:1"
		req.Header.Set(header, "127.0.0.1")
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, req)
		assert.Equal(t, "NOT_LOOPBACK", errCode(t, w), header)
	}
}

// TestDecisionReaderOnlyRefusesChanges: a server wired with SetDecisionReader
// answers list and show and refuses every change before it looks at the
// credential, the Origin or the body. The loopback rule still comes first.
func TestDecisionReaderOnlyRefusesChanges(t *testing.T) {
	api := &stubDecisionAPI{view: fixtureView()}
	s := newDecisionServer(t, "127.0.0.1", nil)
	s.SetDecisionReader(api, DecisionRESTConfig{Auth: headerAuth{}})
	for _, r := range mutationRoutes() {
		for _, principal := range []string{"", "cookie", "frontend", "expired"} {
			for _, origin := range []string{"", ownOrigin, "https://evil.example"} {
				w := do(s, decReq{method: r.method, path: r.path, body: r.body, origin: origin, principal: principal})
				name := r.path + " principal=" + principal + " origin=" + origin
				assert.Equal(t, http.StatusServiceUnavailable, w.Code, name)
				assert.Equal(t, "DECISIONS_UNAVAILABLE", errCode(t, w), name)
			}
		}
		w := do(s, decReq{method: r.method, path: r.path, body: r.body, peer: "192.0.2.7:1"})
		assert.Equal(t, "NOT_LOOPBACK", errCode(t, w), r.path)
	}
	assert.Empty(t, api.calls, "no change reaches the service")
	for _, r := range readRoutes() {
		assert.Equal(t, http.StatusOK, do(s, decReq{method: r.method, path: r.path}).Code, r.path)
	}
	assert.Equal(t, []string{"list", "show"}, api.calls)
}

// TestDecisionAdapterCodesOfThisTicket: the codes that the service's table
// gives to MTIX-219.18 are the ones this guard produces.
func TestDecisionAdapterCodesOfThisTicket(t *testing.T) {
	s := newDecisionServer(t, "127.0.0.1", &stubDecisionAPI{view: fixtureView()})
	produced := map[string]bool{}
	for _, r := range []decReq{{peer: "192.0.2.7:1"}, {origin: "https://evil.example"}} {
		r.method, r.path = http.MethodGet, "/api/v1/decisions"
		produced[errCode(t, do(s, r))] = true
	}
	owned := map[string]bool{}
	for code, ticket := range service.DecisionAdapterErrors {
		if ticket == "MTIX-219.18" {
			owned[code] = true
		}
	}
	assert.Equal(t, owned, produced)
}

// TestDecisionHostileOrigin: the cookie route needs the exact own origin,
// non-empty; every other origin is ORIGIN_MISMATCH (ADR-008 6.3).
func TestDecisionHostileOrigin(t *testing.T) {
	api := &stubDecisionAPI{view: fixtureView()}
	s := newDecisionServer(t, "127.0.0.1", api)
	answer := mutationRoutes()[1]
	for name, origin := range map[string]string{
		"empty":                 "",
		"other loopback port":   "http://127.0.0.1:3000",
		"localhost other port":  "http://localhost:3000",
		"no port (80)":          "http://127.0.0.1",
		"https own port":        "https://127.0.0.1:" + decTestPort,
		"lookalike suffix":      "http://127.0.0.1:" + decTestPort + ".evil.example",
		"userinfo":              "http://127.0.0.1:" + decTestPort + "@evil.example",
		"path":                  ownOrigin + "/x",
		"trailing slash":        ownOrigin + "/",
		"foreign":               "https://evil.example",
		"null":                  "null",
		"other ip same port":    "http://127.0.0.2:" + decTestPort,
		"uppercase scheme":      "HTTP://127.0.0.1:" + decTestPort,
		"v6 without brackets":   "http://::1:" + decTestPort,
		"localhost.evil suffix": "http://localhost.evil.example:" + decTestPort,
	} {
		api.calls = nil
		w := do(s, decReq{method: answer.method, path: answer.path, body: answer.body, origin: origin, principal: "cookie"})
		assert.Equal(t, http.StatusForbidden, w.Code, name)
		assert.Equal(t, "ORIGIN_MISMATCH", errCode(t, w), name)
		assert.Empty(t, api.calls, name)
		assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"), name)
	}
	// Without a session the empty origin is also refused (before SESSION_REQUIRED).
	w := do(s, decReq{method: answer.method, path: answer.path, body: answer.body})
	assert.Equal(t, "ORIGIN_MISMATCH", errCode(t, w))

	// Own origin and its loopback aliases on the same port pass.
	api.result = service.DecisionResult{EventID: "e"}
	for _, origin := range []string{ownOrigin, "http://localhost:" + decTestPort, "http://[::1]:" + decTestPort} {
		w := do(s, decReq{method: answer.method, path: answer.path, body: answer.body, origin: origin, principal: "cookie"})
		assert.Equal(t, http.StatusCreated, w.Code, origin)
	}
	// Reads: an empty Origin is a non-browser caller; a foreign page is refused.
	get := "/api/v1/decisions/" + decTestID
	assert.Equal(t, http.StatusOK, do(s, decReq{method: http.MethodGet, path: get}).Code)
	for _, origin := range []string{"http://127.0.0.1:3000", "https://evil.example"} {
		w := do(s, decReq{method: http.MethodGet, path: get, origin: origin})
		assert.Equal(t, "ORIGIN_MISMATCH", errCode(t, w), origin)
	}
	// Raise, outcome and withdraw take an empty Origin (CLI agents) but never a foreign one.
	for _, r := range mutationRoutes()[2:4] {
		w := do(s, decReq{method: r.method, path: r.path, body: r.body, origin: "http://127.0.0.1:3000"})
		assert.Equal(t, "ORIGIN_MISMATCH", errCode(t, w), r.path)
	}
}

func TestDecisionHostileFrontendRoute(t *testing.T) {
	api := &stubDecisionAPI{view: fixtureView(), page: service.DecisionPage{}, result: service.DecisionResult{EventID: "e"}}
	s := newDecisionServer(t, "127.0.0.1", api)
	allowed := []route{
		{http.MethodGet, "/api/v1/decisions", ""},
		{http.MethodGet, "/api/v1/decisions/" + decTestID, ""},
		mutationRoutes()[1],
	}
	for _, r := range allowed {
		w := do(s, decReq{method: r.method, path: r.path, body: r.body, principal: "frontend"})
		assert.Less(t, w.Code, 300, "allowed: "+r.method+" "+r.path+" "+w.Body.String())
	}
	for _, r := range []route{mutationRoutes()[0], mutationRoutes()[2], mutationRoutes()[3], mutationRoutes()[4], mutationRoutes()[5], mutationRoutes()[6]} {
		api.calls = nil
		w := do(s, decReq{method: r.method, path: r.path, body: r.body, principal: "frontend"})
		assert.Equal(t, http.StatusForbidden, w.Code, r.path)
		assert.Equal(t, "NOT_ALLOWED_VIA_FRONTEND", errCode(t, w), r.path)
		assert.Empty(t, api.calls)
	}
	// Registered origin: exact match required; empty or other is ORIGIN_MISMATCH.
	ans := mutationRoutes()[1]
	for origin, ok := range map[string]bool{"https://app.example": true, "": false, "https://evil.example": false, ownOrigin: false} {
		w := do(s, decReq{method: ans.method, path: ans.path, body: ans.body, principal: "frontend-origin", origin: origin})
		if ok {
			assert.Equal(t, http.StatusCreated, w.Code, origin)
		} else {
			assert.Equal(t, "ORIGIN_MISMATCH", errCode(t, w), origin)
		}
	}
	// Registered without an origin: empty accepted, any Origin refused.
	assert.Equal(t, "ORIGIN_MISMATCH", errCode(t, do(s, decReq{method: ans.method, path: ans.path, body: ans.body, principal: "frontend", origin: "https://app.example"})))
	// The own-origin rule does not apply on the front-end route; loopback still does.
	w := do(s, decReq{method: ans.method, path: ans.path, body: ans.body, principal: "frontend", peer: "192.0.2.9:1"})
	assert.Equal(t, "NOT_LOOPBACK", errCode(t, w))
}

// TestDecisionNoAllowCredentials pins that no decisions response, any status,
// carries Access-Control-Allow-Credentials (ADR-008 6.3).
func TestDecisionNoAllowCredentials(t *testing.T) {
	api := &stubDecisionAPI{view: fixtureView(), page: service.DecisionPage{}, result: service.DecisionResult{EventID: "e"}}
	s := newDecisionServer(t, "127.0.0.1", api)
	routes := append(mutationRoutes(), readRoutes()...)
	for _, origin := range []string{"", ownOrigin, "http://127.0.0.1:3000", "https://evil.example"} {
		for _, r := range routes {
			for _, p := range []string{"", "cookie", "frontend"} {
				w := do(s, decReq{method: r.method, path: r.path, body: r.body, origin: origin, principal: p})
				require.Empty(t, w.Header().Values("Access-Control-Allow-Credentials"), r.method+" "+r.path+" origin="+origin+" p="+p)
			}
			w := do(s, decReq{method: http.MethodOptions, path: r.path, origin: origin})
			require.Empty(t, w.Header().Values("Access-Control-Allow-Credentials"), "preflight "+r.path+" origin="+origin)
		}
	}
}
