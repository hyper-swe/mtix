// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

const (
	decTestPort = "6849"
	decTestID   = "01912345-6789-7abc-8123-123456789abc"
	// decTestToken is the bearer token that a network bind asks for (NFR-5.2);
	// do always sends it, so a refusal in a test comes from the decisions guard.
	decTestToken = "decision-test-token"
)

// stubDecisionAPI records the last call of each method and returns canned
// results; the handlers hold no rule, so the service itself is not needed.
type stubDecisionAPI struct {
	view    service.DecisionView
	page    service.DecisionPage
	result  service.DecisionResult
	err     error
	calls   []string
	viewer  string
	filter  service.DecisionFilter
	raise   service.RaiseRequest
	answer  service.AnswerRequest
	outcome service.OutcomeRequest
	wd      service.WithdrawRequest
	ref     string
}

func (a *stubDecisionAPI) note(name, ref string) { a.calls = append(a.calls, name); a.ref = ref }

func (a *stubDecisionAPI) Raise(_ context.Context, r service.RaiseRequest) (service.DecisionResult, error) {
	a.note("raise", "")
	a.raise = r
	return a.result, a.err
}
func (a *stubDecisionAPI) Answer(_ context.Context, r service.AnswerRequest) (service.DecisionResult, error) {
	a.note("answer", r.Ref)
	a.answer = r
	return a.result, a.err
}
func (a *stubDecisionAPI) Outcome(_ context.Context, r service.OutcomeRequest) (service.DecisionResult, error) {
	a.note("outcome", r.Ref)
	a.outcome = r
	return a.result, a.err
}
func (a *stubDecisionAPI) Withdraw(_ context.Context, r service.WithdrawRequest) (service.DecisionResult, error) {
	a.note("withdraw", r.Ref)
	a.wd = r
	return a.result, a.err
}
func (a *stubDecisionAPI) AckClosed(_ context.Context, ref, viewer string) error {
	a.note("ack-closed", ref)
	a.viewer = viewer
	return a.err
}
func (a *stubDecisionAPI) AckAttention(_ context.Context, ref, viewer string) error {
	a.note("ack-attention", ref)
	a.viewer = viewer
	return a.err
}
func (a *stubDecisionAPI) SetAside(_ context.Context, ref, viewer string) error {
	a.note("set-aside", ref)
	a.viewer = viewer
	return a.err
}
func (a *stubDecisionAPI) Show(_ context.Context, ref, viewer string) (service.DecisionView, error) {
	a.note("show", ref)
	a.viewer = viewer
	return a.view, a.err
}
func (a *stubDecisionAPI) List(_ context.Context, viewer string, f service.DecisionFilter) (service.DecisionPage, error) {
	a.note("list", "")
	a.viewer, a.filter = viewer, f
	return a.page, a.err
}

// headerAuth picks the principal from X-Test-Principal: "cookie", "frontend",
// "frontend-origin" (registered origin https://app.example) or an error code.
type headerAuth struct{}

func (headerAuth) Authenticate(c *gin.Context) (*DecisionPrincipal, error) {
	switch c.GetHeader("X-Test-Principal") {
	case "cookie":
		return &DecisionPrincipal{ID: "founder", Kind: "user", Channel: "web", Route: DecisionRouteCookie}, nil
	case "frontend":
		return &DecisionPrincipal{ID: "user-1", Kind: "user", Channel: "frontend:hyperswe", Route: DecisionRouteFrontend}, nil
	case "frontend-origin":
		return &DecisionPrincipal{ID: "user-1", Kind: "user", Channel: "frontend:hyperswe", Route: DecisionRouteFrontend,
			FrontendOrigin: "https://app.example"}, nil
	case "expired":
		return nil, &DecisionAPIError{Status: http.StatusUnauthorized, Code: "TOKEN_EXPIRED", Msg: "token expired"}
	}
	return nil, nil
}

func fixedNow() time.Time { return time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC) }

func newDecisionServer(t *testing.T, bind string, api DecisionAPI) *Server {
	t.Helper()
	clock := fixedNow
	s := NewServer(Services{}, slog.New(slog.NewTextHandler(io.Discard, nil)),
		ServerConfig{Bind: bind, Port: decTestPort, InsecureBind: !isLoopbackHost(bind), AuthToken: decTestToken}, clock)
	if api != nil {
		s.SetDecisionAPI(api, DecisionRESTConfig{Auth: headerAuth{}})
	}
	return s
}

type decReq struct {
	method, path, body, origin, principal, ifNoneMatch, peer string
	noCSRF, viewRequest                                      bool
}

// do sends the request from a loopback peer to the loopback Host unless told otherwise.
func do(s *Server, r decReq) *httptest.ResponseRecorder {
	var body io.Reader
	if r.body != "" {
		body = strings.NewReader(r.body)
	}
	req := httptest.NewRequest(r.method, r.path, body)
	req.Host = "127.0.0.1:" + decTestPort
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("Authorization", "Bearer "+decTestToken)
	if r.peer != "" {
		req.RemoteAddr = r.peer
	}
	if r.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.viewRequest || (r.method != http.MethodGet && !r.noCSRF) {
		req.Header.Set("X-Requested-With", "mtix")
	}
	for k, v := range map[string]string{"Origin": r.origin, "X-Test-Principal": r.principal, "If-None-Match": r.ifNoneMatch} {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, req)
	return w
}

func decodeMap(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &m), w.Body.String())
	return m
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	e, _ := decodeMap(t, w)["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

// fixtureView is the service view that renders to docs/schemas/fixtures/resource-open.json.
func fixtureView() service.DecisionView {
	raised, _ := uuidV7Time(decTestID)
	req := &model.DecisionRequest{Question: "Proceed?", AnswerableBy: "user", RequiresOutcome: true,
		Asker:   model.DecisionActor{Kind: "agent"},
		Options: []model.DecisionOption{{ID: "yes", Label: "Yes", Input: &model.DecisionInput{Type: "text", Required: true}, NoteRequired: true}},
		Links:   []model.DecisionLink{{Kind: "review", Label: "review", URL: "https://example.com", OpenBeforeAnswer: true}},
		Source:  map[string]string{"run": "r"}}
	ev := service.DecisionFoldEvent{ID: decTestID, Author: "asker", To: "user"}
	ev.Payload.Kind = "request"
	ev.Payload.DecisionRequest = req
	return service.DecisionView{ID: decTestID, NodeID: "T-1.1", ShortID: "d-20544a5f", Asker: "asker", To: "user", Request: req,
		Card: service.DecisionFoldCard{State: service.DecisionOpen}, Events: []service.DecisionFoldEvent{ev}, RaisedAt: &raised}
}
