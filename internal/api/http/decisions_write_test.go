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

const ownOrigin = "http://127.0.0.1:" + decTestPort

func TestDecisionRESTAnswer(t *testing.T) {
	api := &stubDecisionAPI{view: fixtureView(), result: service.DecisionResult{EventID: "e1", DecisionID: decTestID, State: service.DecisionAnswered}}
	s := newDecisionServer(t, "127.0.0.1", api)
	path := "/api/v1/decisions/" + decTestID + "/answers"
	body := `{"option":"yes","note":"n","input_value":"v","request_key":"k1","opened_links":["https://example.com"]}`

	w := do(s, decReq{method: http.MethodPost, path: path, body: body, origin: ownOrigin, principal: "cookie"})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	got := decodeMap(t, w)
	assert.Equal(t, "mtix.decision/1", got["schema"])
	assert.Equal(t, decTestID, got["id"])
	assert.Equal(t, "Proceed?", got["question"])
	assert.NotEmpty(t, got["now"])
	assert.Equal(t, []string{"show", "answer", "show"}, api.calls)
	assert.Equal(t, "founder", api.viewer)
	a := api.answer
	assert.Equal(t, "founder", a.Author, "author is the bound id")
	assert.Equal(t, decTestID, a.Ref)
	assert.Equal(t, "k1", a.RequestKey)
	assert.Equal(t, "yes", a.Answer.Option)
	assert.Equal(t, "n", a.Answer.Note)
	assert.Equal(t, "v", a.Answer.InputValue)
	assert.Equal(t, "web", a.Answer.Channel)
	assert.Equal(t, "user", a.Answer.Decider.Kind)
	assert.Equal(t, []int{0}, a.Answer.OpenedLinks, "urls map to link indexes")
	api.view.Request.Links = append(api.view.Request.Links, api.view.Request.Links[0])
	w = do(s, decReq{method: http.MethodPost, path: path, body: body, origin: ownOrigin, principal: "cookie"})
	require.Equal(t, http.StatusCreated, w.Code)
	assert.Equal(t, []int{0, len(api.view.Request.Links) - 1}, api.answer.Answer.OpenedLinks)

	api.result.Idempotent = true
	w = do(s, decReq{method: http.MethodPost, path: path, body: body, origin: ownOrigin, principal: "cookie"})
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, true, decodeMap(t, w)["idempotent"])

	for name, bad := range map[string]string{
		"unknown member": `{"option":"yes","request_key":"k","author":"root"}`,
		"unknown link":   `{"option":"yes","request_key":"k","opened_links":["https://evil.example"]}`,
		"not json":       `nope`,
		"trailing":       `{"option":"yes","request_key":"k"} {}`,
	} {
		w = do(s, decReq{method: http.MethodPost, path: path, body: bad, origin: ownOrigin, principal: "cookie"})
		assert.Equal(t, http.StatusBadRequest, w.Code, name)
		assert.Equal(t, "INVALID_INPUT", errCode(t, w), name)
	}

	// No session: SESSION_REQUIRED, and the service is never called.
	api.calls = nil
	w = do(s, decReq{method: http.MethodPost, path: path, body: body, origin: ownOrigin})
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, "SESSION_REQUIRED", errCode(t, w))
	assert.Empty(t, api.calls)

	// Missing CSRF header.
	w = do(s, decReq{method: http.MethodPost, path: path, body: body, origin: ownOrigin, principal: "cookie", noCSRF: true})
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, "CSRF_VIOLATION", errCode(t, w))

	// A token error from the credential seam passes through.
	w = do(s, decReq{method: http.MethodPost, path: path, body: body, origin: ownOrigin, principal: "expired"})
	assert.Equal(t, "TOKEN_EXPIRED", errCode(t, w))
}

// TestDecisionRESTBody_TrailingData_IsRefused: a body is one JSON object and
// nothing more on every route that reads one. White space may follow it.
func TestDecisionRESTBody_TrailingData_IsRefused(t *testing.T) {
	api := &stubDecisionAPI{view: fixtureView(), result: service.DecisionResult{EventID: "e1"}}
	s := newDecisionServer(t, "127.0.0.1", api)
	for _, r := range mutationRoutes()[:4] {
		for _, tail := range []string{"}", "]", " {}", "x"} {
			api.calls = nil
			w := do(s, decReq{method: r.method, path: r.path, body: r.body + tail, origin: ownOrigin, principal: "cookie"})
			assert.Equal(t, http.StatusBadRequest, w.Code, "%s tail=%q", r.path, tail)
			assert.Equal(t, "INVALID_INPUT", errCode(t, w), "%s tail=%q", r.path, tail)
			assert.Empty(t, api.calls, "%s tail=%q", r.path, tail)
		}
		w := do(s, decReq{method: r.method, path: r.path, body: r.body + " \r\n\t", origin: ownOrigin, principal: "cookie"})
		assert.Equal(t, http.StatusCreated, w.Code, r.path)
	}
}

// TestParseAttestation_TrailingData_IsRefused: the attestation header follows
// the same rule as a body.
func TestParseAttestation_TrailingData_IsRefused(t *testing.T) {
	const header = `{"frontend":"hyperswe","user":"user-1","clicked_at":"2026-10-30T12:00:00Z"}`
	for _, tail := range []string{"}", "]", " {}", "x"} {
		_, err := parseAttestation(header + tail)
		assert.Error(t, err, "tail=%q", tail)
	}
	a, err := parseAttestation(header + " \t")
	require.NoError(t, err)
	require.NotNil(t, a)
	assert.Equal(t, "user-1", a.User)
}

func TestDecisionRESTAnswerViaFrontend(t *testing.T) {
	api := &stubDecisionAPI{view: fixtureView(), result: service.DecisionResult{EventID: "e1"}}
	s := newDecisionServer(t, "127.0.0.1", api)
	path := "/api/v1/decisions/" + decTestID + "/answers"
	w := do(s, decReq{method: http.MethodPost, path: path, body: `{"option":"yes","request_key":"k"}`, principal: "frontend"})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, "mtix.decision/1", decodeMap(t, w)["schema"])
	assert.Equal(t, "frontend:hyperswe", api.answer.Answer.Channel)
	assert.Nil(t, api.answer.Answer.Attestation, "no header: the service answers ATTESTATION_REQUIRED")
}

func TestDecisionRESTAsker(t *testing.T) {
	api := &stubDecisionAPI{result: service.DecisionResult{EventID: "e2", DecisionID: decTestID}}
	s := newDecisionServer(t, "127.0.0.1", api)
	base := "/api/v1/decisions"
	for _, tc := range []struct{ name, path, body string }{
		{"raise", base, `{"ticket_id":"T-1","to":"founder","request_key":"k","request":{"question":"Q?"}}`},
		{"outcome", base + "/" + decTestID + "/outcomes", `{"answer":"a1","result":"applied","request_key":"k"}`},
		{"withdraw", base + "/" + decTestID + "/withdraw", `{"request_key":"k","reason_code":"other"}`},
	} {
		api.calls = nil
		w := do(s, decReq{method: http.MethodPost, path: tc.path, body: tc.body, origin: ownOrigin, principal: "cookie"})
		require.Equal(t, http.StatusCreated, w.Code, tc.name+" "+w.Body.String())
		assert.Equal(t, []string{tc.name}, api.calls)
	}
	assert.Equal(t, "founder", api.wd.Author)
	assert.Equal(t, "T-1", api.raise.TicketID)
	assert.Equal(t, "Q?", api.raise.Request.Question)
	assert.Equal(t, "applied", api.outcome.Result)

	// Without a principal the author is X-Agent-ID; empty reaches the service as "".
	w := do(s, decReq{method: http.MethodPost, path: base + "/" + decTestID + "/withdraw", body: `{"request_key":"k"}`})
	require.Equal(t, http.StatusCreated, w.Code)
	assert.Equal(t, "", api.wd.Author)
}

func TestDecisionRESTAcks(t *testing.T) {
	api := &stubDecisionAPI{}
	s := newDecisionServer(t, "127.0.0.1", api)
	for _, name := range []string{"ack-closed", "ack-attention", "set-aside"} {
		path := "/api/v1/decisions/" + decTestID + "/" + name
		w := do(s, decReq{method: http.MethodPost, path: path, origin: ownOrigin, principal: "cookie"})
		require.Equal(t, http.StatusOK, w.Code, name+" "+w.Body.String())
		assert.Equal(t, name, api.calls[len(api.calls)-1])
		assert.Equal(t, "founder", api.viewer)
		w = do(s, decReq{method: http.MethodPost, path: path, origin: ownOrigin})
		assert.Equal(t, "SESSION_REQUIRED", errCode(t, w), name)
	}
}

// TestDecisionRESTErrorMapping: every service code keeps its code and gets
// the documented status; other errors give 500 without detail.
func TestDecisionRESTErrorMapping(t *testing.T) {
	want := map[service.DecisionCode]int{
		service.DecisionNotFound: 404, service.DecisionAmbiguousID: 409, service.DecisionInvalidInput: 400,
		service.DecisionInputRequired: 400, service.DecisionNoteRequired: 400, service.DecisionLinkRequired: 400,
		service.DecisionLinkNotOpened: 400, service.DecisionConflict: 409, service.DecisionConflictedCode: 409,
		service.DecisionWithdrawnCode: 409, service.DecisionSupersededCode: 409, service.DecisionAppliedCode: 409,
		service.DecisionTicketDeletedCode: 409, service.DecisionUnsupported: 422, service.DecisionSelfAnswer: 403,
		service.DecisionNotAnAnswerer: 403, service.DecisionUserChannel: 403, service.DecisionNotAsker: 403,
		service.DecisionIdentityRequired: 403, service.DecisionAttestation: 403, service.DecisionRateLimited: 429,
		service.DecisionCode("BUSY"): 503, service.DecisionCode("NOT_MAPPED_YET"): 500,
	}
	api := &stubDecisionAPI{}
	s := newDecisionServer(t, "127.0.0.1", api)
	for code, status := range want {
		api.err = &service.DecisionError{Code: code, Msg: "m", Fix: "f"}
		w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions/" + decTestID})
		assert.Equal(t, status, w.Code, string(code))
		assert.Equal(t, string(code), errCode(t, w))
		assert.Equal(t, "f", decodeMap(t, w)["error"].(map[string]any)["fix"])
		wantRetry := ""
		if code == "BUSY" {
			wantRetry = "1"
		}
		assert.Equal(t, wantRetry, w.Header().Get("Retry-After"), string(code))
	}
	api.err = assert.AnError
	w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions/" + decTestID})
	assert.Equal(t, 500, w.Code)
	assert.NotContains(t, w.Body.String(), assert.AnError.Error())
}

func TestDecisionRESTSecondAnswerDoesNotRequireOpen(t *testing.T) {
	v := fixtureView()
	v.Card.State = service.DecisionAnswered
	v.Request.Answerers = []string{"founder"}
	v.Answers = []service.DecisionAnswerView{{Author: v.To, Option: "yes"}}
	api := &stubDecisionAPI{view: v, result: service.DecisionResult{EventID: "second", DecisionID: v.ID, State: service.DecisionConflicted}}
	s := newDecisionServer(t, "127.0.0.1", api)
	w := do(s, decReq{method: http.MethodPost, path: "/api/v1/decisions/" + v.ID + "/answers", origin: ownOrigin, principal: "cookie",
		body: `{"option":"yes","note":"n","input_value":"other","request_key":"k2","opened_links":["https://example.com"]}`})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.Equal(t, "founder", api.answer.Author)
	require.False(t, api.answer.OnlyOpen)
}

func TestDecisionAnswerSavedNoticeAndRepeat(t *testing.T) {
	api := &stubDecisionAPI{result: service.DecisionResult{DecisionID: decTestID, EventID: "recorded", CardUnavailable: true}}
	s := newDecisionServer(t, "127.0.0.1", api)
	t.Cleanup(s.wsHub.Close)
	s.wsHub = NewWSHub(s.logger)
	t.Cleanup(s.wsHub.Close)
	req := decReq{method: http.MethodPost, path: decisionListPath + "/" + decTestID + "/answers", principal: "cookie", origin: ownOrigin, body: `{"option":"yes","request_key":"stable"}`}
	first := do(s, req)
	require.Equal(t, http.StatusInternalServerError, first.Code)
	body := decodeMap(t, first)
	require.Equal(t, true, body["saved"])
	require.Equal(t, decTestID, body["id"])
	require.Equal(t, "recorded", body["event_id"])
	require.Equal(t, "INTERNAL_ERROR", errCode(t, first))
	require.Len(t, s.wsHub.broadcast, 1)
	require.Equal(t, service.EventType("decision.changed"), (<-s.wsHub.broadcast).Type)
	api.result.Idempotent = true
	again := do(s, req)
	require.Equal(t, http.StatusOK, again.Code)
	repeat := decodeMap(t, again)
	require.Equal(t, true, repeat["idempotent"])
	require.Equal(t, decTestID, repeat["id"])
	require.Equal(t, "recorded", repeat["event_id"])
	require.Empty(t, s.wsHub.broadcast)
	api.view = fixtureView()
	api.result = service.DecisionResult{DecisionID: decTestID, EventID: "next", State: service.DecisionAnswered}
	req.body = `{"option":"yes","request_key":"another"}`
	normal := do(s, req)
	require.Equal(t, http.StatusCreated, normal.Code)
	require.Equal(t, decodeMap(t, do(s, decReq{method: http.MethodGet, path: decisionListPath + "/" + decTestID, principal: "cookie", origin: ownOrigin})), decodeMap(t, normal))
}

func TestDecisionRESTRaiseRejectsSupersedes(t *testing.T) {
	api := &stubDecisionAPI{}
	s := newDecisionServer(t, "127.0.0.1", api)
	for _, value := range []string{"null", "[]", `["old"]`} {
		body := `{"ticket_id":"T-1","to":"founder","request_key":"k","request":{"question":"Q?","supersedes":` + value + `}}`
		w := do(s, decReq{method: http.MethodPost, path: "/api/v1/decisions", body: body, origin: ownOrigin, principal: "cookie"})
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), "Omit supersedes")
		require.Empty(t, api.calls)
	}
}

func TestDecisionRESTRaise_LittleBackground_AddsWarnings(t *testing.T) {
	api := &stubDecisionAPI{result: service.DecisionResult{EventID: "e2", DecisionID: decTestID,
		Background: &service.DecisionBackgroundGap{Characters: 7}}}
	s := newDecisionServer(t, "127.0.0.1", api)
	req := decReq{method: http.MethodPost, path: "/api/v1/decisions", origin: ownOrigin, principal: "cookie",
		body: `{"ticket_id":"T-1","to":"founder","request_key":"k","request":{"question":"Q?"}}`}
	warnings, ok := decodeMap(t, do(s, req))["warnings"].([]any)
	require.True(t, ok)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "has little background (7 characters)")
	api.result.Background = nil
	assert.NotContains(t, decodeMap(t, do(s, req)), "warnings", "absent when there are none")
}
