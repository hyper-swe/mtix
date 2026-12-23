// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

type committedAPI struct {
	*service.DecisionService
	failShow bool
}

func (a *committedAPI) Show(ctx context.Context, ref, viewer string) (service.DecisionView, error) {
	if a.failShow {
		return service.DecisionView{}, &service.DecisionError{Code: service.DecisionNotFound, Msg: "private read failure"}
	}
	return a.DecisionService.Show(ctx, ref, viewer)
}

func answerFixture(t *testing.T) (*committedAPI, string) {
	t.Helper()
	return instrumentedAnswer(t, func(st service.DecisionStore) service.DecisionStore { return st })
}

func instrumentedAnswer(t *testing.T, wrap func(service.DecisionStore) service.DecisionStore) (*committedAPI, string) {
	t.Helper()
	st, err := sqlite.New(t.TempDir(), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	nodes := service.NewNodeService(st, &service.NoopBroadcaster{}, &service.StaticConfig{}, slog.Default(), fixedNow)
	node, err := nodes.CreateNode(t.Context(), &service.CreateNodeRequest{Project: "TEST", Title: "Review", Creator: "owner"})
	require.NoError(t, err)
	svc, err := service.NewDecisionService(wrap(service.NewSQLiteDecisionStore(st)), service.DecisionConfig{Now: func() time.Time {
		return fixedNow().AddDate(100, 0, 0)
	}})
	require.NoError(t, err)
	r, err := svc.Raise(t.Context(), service.RaiseRequest{
		Author: "owner", TicketID: node.ID, To: "founder", RequestKey: "ask",
		Request: model.DecisionRequest{Question: "Proceed?", AnswerableBy: "user",
			Asker: model.DecisionActor{Kind: "agent"}, Options: []model.DecisionOption{{ID: "yes", Label: "Yes"}}},
	})
	require.NoError(t, err)
	require.NoError(t, svc.SetAside(t.Context(), r.EventID, "founder"))
	return &committedAPI{DecisionService: svc}, r.EventID
}

func TestDecisionCommittedAnswer(t *testing.T) {
	for _, fail := range []bool{true, false} {
		api, id := answerFixture(t)
		s := newDecisionServer(t, "127.0.0.1", api)
		t.Cleanup(s.wsHub.Close)
		s.wsHub = NewWSHub(s.logger)
		t.Cleanup(s.wsHub.Close)
		get := decReq{method: http.MethodGet, path: decisionListPath + "/" + id, principal: "cookie"}
		before := do(s, get)
		require.NotEmpty(t, before.Header().Get("ETag"))
		require.Empty(t, decodeMap(t, before)["answers"])
		post := decReq{method: http.MethodPost, path: get.path + "/answers", principal: "cookie",
			origin: ownOrigin, body: `{"option":"yes","request_key":"answer-key"}`}
		api.failShow = fail
		first := do(s, post)
		api.failShow = false
		get.ifNoneMatch = before.Header().Get("ETag")
		after := do(s, get)
		require.Equal(t, http.StatusOK, after.Code)
		view := decodeMap(t, after)
		require.Len(t, view["answers"], 1)
		require.Len(t, view["timeline"], 2)
		require.Equal(t, "answered", view["state"])
		require.Contains(t, view["view_flags"], "set_aside")
		other := do(s, decReq{method: http.MethodGet, path: get.path, principal: "frontend"})
		require.Equal(t, http.StatusOK, other.Code)
		require.NotContains(t, decodeMap(t, other)["view_flags"], "set_aside")
		if fail {
			require.Equal(t, http.StatusInternalServerError, first.Code)
			require.Equal(t, "INTERNAL_ERROR", errCode(t, first))
			require.Equal(t, true, decodeMap(t, first)["saved"])
			require.Contains(t, first.Body.String(), "saved")
			require.Contains(t, first.Body.String(), "same request key")
			require.NotContains(t, first.Body.String(), "private read failure")
		} else {
			require.Equal(t, http.StatusCreated, first.Code)
			require.Equal(t, view, decodeMap(t, first))
		}
		again := do(s, post)
		require.Equal(t, http.StatusOK, again.Code)
		require.Equal(t, true, decodeMap(t, again)["idempotent"])
		require.Equal(t, view, decodeMap(t, do(s, get)))
		require.Len(t, s.wsHub.broadcast, 1)
	}
}

func TestDecisionSavedBeforeCardRead(t *testing.T) {
	for _, principal := range []string{"cookie", "frontend"} {
		api := &stubDecisionAPI{result: service.DecisionResult{DecisionID: decTestID, EventID: "recorded"}}
		s := newDecisionServer(t, "127.0.0.1", api)
		req := decReq{method: http.MethodPost, path: decisionListPath + "/" + decTestID + "/answers",
			principal: principal, body: `{"option":"yes","request_key":"stable"}`}
		if principal == "cookie" {
			req.origin = ownOrigin
		}
		api.result.CardUnavailable = true
		response := do(s, req)
		require.Equal(t, http.StatusInternalServerError, response.Code)
		body := decodeMap(t, response)
		require.Equal(t, true, body["saved"])
		require.Equal(t, decTestID, body["id"])
		require.Equal(t, "recorded", body["event_id"])
		require.Equal(t, []string{"answer"}, api.calls)
	}
}
