// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

const decisionListPath = "/api/v1/decisions"

// A GET label is not proof of human activity. Keep the pull capability out
// of both the reader and its configuration, even for a caller with a session.
func TestDecisionReadsNeverPull(t *testing.T) {
	_, hook := reflect.TypeFor[DecisionRESTConfig]().FieldByName("Pull")
	require.False(t, hook)
	_, method := reflect.TypeFor[DecisionReader]().MethodByName("Pull")
	require.False(t, method)
	api := &stubDecisionAPI{view: fixtureView()}
	s := newDecisionServer(t, "localhost", nil)
	t.Cleanup(s.wsHub.Close)
	s.SetDecisionReader(api, DecisionRESTConfig{Auth: headerAuth{}})
	now := fixedNow()
	s.clock = func() time.Time { return now }
	for _, endpoint := range []string{"", "/" + decTestID} {
		for _, principal := range []string{"", "cookie"} {
			req := decReq{method: http.MethodGet, path: decisionListPath + endpoint, principal: principal}
			first := do(s, req)
			require.Equal(t, http.StatusOK, first.Code)
			req.ifNoneMatch = first.Header().Get("ETag")
			require.NotEmpty(t, req.ifNoneMatch)
			require.NotContains(t, decodeMap(t, first), "synced_at")
			for _, marker := range []string{"?activity=open", "", "?activity=refresh", "?activity=open&activity=refresh"} {
				now = now.Add(service.HubContactFastWindow)
				req.path = decisionListPath + endpoint + marker
				req.viewRequest = true
				api.calls = nil
				require.Equal(t, http.StatusNotModified, do(s, req).Code)
				want := "list"
				if endpoint != "" {
					want = "show"
				}
				require.Equal(t, []string{want}, api.calls)
			}
		}
	}
}

func TestDecisionActivityHint(t *testing.T) {
	s := testServerWith(t, slog.Default(), ServerConfig{Bind: "localhost", Port: decTestPort})
	s.SetDecisionAPI(&stubDecisionAPI{view: fixtureView()}, DecisionRESTConfig{Auth: headerAuth{}})
	ts := httptest.NewServer(s.Router())
	t.Cleanup(ts.Close)
	t.Cleanup(s.wsHub.Close)
	conn := wsConnect(t, ts)
	require.Eventually(t, func() bool { return s.wsHub.ClientCount() == 1 }, time.Second, time.Millisecond)
	w := do(s.Server, decReq{method: http.MethodPost, path: decisionListPath + "/" + decTestID + "/answers",
		body: `{"option":"yes","request_key":"answer-1"}`, origin: ownOrigin, principal: "cookie"})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	hint := readWSMessage(t, conn)
	require.Equal(t, service.EventType("decision.changed"), hint.Type)
	require.Empty(t, hint.NodeID)
	require.Empty(t, hint.Author)
	require.Empty(t, hint.Data)
}

func TestDecisionHintOnlyAfterChanges(t *testing.T) {
	api := &stubDecisionAPI{view: fixtureView()}
	s := newDecisionServer(t, "localhost", api)
	t.Cleanup(s.wsHub.Close)
	// Inspect the queue before a dispatcher consumes the hints.
	s.wsHub = NewWSHub(s.logger)
	t.Cleanup(s.wsHub.Close)
	req := decReq{method: http.MethodPost, path: decisionListPath + "/" + decTestID + "/answers",
		body: `{"option":"yes","request_key":"answer-1"}`, origin: ownOrigin, principal: "cookie"}
	api.result.Idempotent = true
	require.Equal(t, http.StatusOK, do(s, req).Code)
	api.err = &service.DecisionError{Code: service.DecisionNotFound, Msg: "missing"}
	require.Equal(t, http.StatusNotFound, do(s, req).Code)
	require.Empty(t, s.wsHub.broadcast)
	api.err = nil
	req.path = decisionListPath + "/" + decTestID + "/ack-closed"
	req.body = "{}"
	require.Equal(t, http.StatusOK, do(s, req).Code)
	require.Len(t, s.wsHub.broadcast, 1)
	require.Equal(t, service.Event{Type: "decision.changed", Timestamp: fixedNow()}, <-s.wsHub.broadcast)
}
