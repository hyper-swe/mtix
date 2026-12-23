// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"log/slog"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// openDecisionBoard opens the board file with a fresh store, service and
// server, as a start of `mtix serve` does.
func openDecisionBoard(t *testing.T, path string) (*sqlite.Store, *service.DecisionService, *Server) {
	t.Helper()
	st, err := sqlite.New(path, slog.Default())
	require.NoError(t, err)
	svc, err := service.NewDecisionService(service.NewSQLiteDecisionStore(st), service.DecisionConfig{Now: func() time.Time { return time.Now().UTC() }})
	require.NoError(t, err)
	return st, svc, newDecisionServer(t, "127.0.0.1", svc)
}

// seedDecisionStates raises one decision for each state and returns the state
// by full id.
func seedDecisionStates(t *testing.T, svc *service.DecisionService) map[string]service.DecisionState {
	t.Helper()
	ctx := t.Context()
	raise := func(key, requestKey, question string) string {
		res, err := svc.Raise(ctx, service.RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: requestKey,
			Request: model.DecisionRequest{Question: question, Key: key, Asker: model.DecisionActor{Kind: "agent"}, AnswerableBy: "user",
				Options: []model.DecisionOption{{ID: "yes", Label: "Yes"}, {ID: "no", Label: "No"}}}})
		require.NoError(t, err)
		return res.EventID
	}
	answer := func(id string) string {
		res, err := svc.Answer(ctx, service.AnswerRequest{Ref: id, Author: "founder", RequestKey: "a-" + id,
			Answer: model.DecisionAnswer{Option: "yes", Decider: model.DecisionActor{Kind: "user"}, Channel: "cli-tty"}})
		require.NoError(t, err)
		return res.EventID
	}
	open, answered, applied := raise("k1", "r1", "One?"), raise("k2", "r2", "Two?"), raise("k3", "r3", "Three?")
	withdrawn, superseded := raise("k4", "r4", "Four?"), raise("k5", "r5", "Five?")
	answer(answered)
	_, err := svc.Outcome(ctx, service.OutcomeRequest{Ref: applied, Author: "agent-a", RequestKey: "o", Answer: answer(applied), Result: "applied"})
	require.NoError(t, err)
	_, err = svc.Withdraw(ctx, service.WithdrawRequest{Ref: withdrawn, Author: "agent-a", RequestKey: "w", Withdraw: model.DecisionWithdraw{ReasonCode: "moot"}})
	require.NoError(t, err)
	next := raise("k5", "r6", "Five, asked again?")
	return map[string]service.DecisionState{open: service.DecisionOpen, answered: service.DecisionAnswered, applied: service.DecisionApplied,
		withdrawn: service.DecisionWithdrawn, superseded: service.DecisionSuperseded, next: service.DecisionOpen}
}

// TestDecisionRESTAddressAfterRestart_MTIX_219_69 pins that the full id opens
// the same decision in every state, before and after the server is started
// again on the same board file.
func TestDecisionRESTAddressAfterRestart_MTIX_219_69(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.db")
	st, svc, server := openDecisionBoard(t, path)
	now := time.Now().UTC()
	require.NoError(t, st.CreateNode(t.Context(), &model.Node{ID: "MTIX-1", Project: "MTIX", Title: "t", Status: model.StatusOpen,
		NodeType: model.NodeTypeEpic, Priority: model.PriorityMedium, Weight: 1, CreatedAt: now, UpdatedAt: now, ContentHash: "h"}))
	want := seedDecisionStates(t, svc)
	require.Len(t, want, 6)

	questions := map[string]any{}
	opensAll := func(s *Server, when string) {
		for id, state := range want {
			w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions/" + id})
			require.Equal(t, http.StatusOK, w.Code, "%s, %s: %s", when, state, w.Body.String())
			body := decodeMap(t, w)
			assert.Equal(t, id, body["id"], when)
			assert.Equal(t, string(state), body["state"], when)
			if questions[id] == nil {
				questions[id] = body["question"]
			}
			assert.Equal(t, questions[id], body["question"], when)
		}
	}
	opensAll(server, "before the restart")
	require.NoError(t, st.Close())

	st, _, server = openDecisionBoard(t, path)
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	opensAll(server, "after the restart")
}
