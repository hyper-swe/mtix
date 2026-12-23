// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

func TestDecisionWriteDeleteDuringLookup(t *testing.T) {
	for _, verb := range []string{"answer", "outcome", "withdraw", "direct"} {
		t.Run(verb, func(t *testing.T) {
			a, b := twoReplicas(t, "MTIX-1", "MTIX-1.1")
			id := a.raise(t, "MTIX-1.1", "raise-1")
			answer := AnswerRequest{Ref: id, Author: "founder", RequestKey: "answer-1", Answer: okAnswer("approve")}
			var prior DecisionResult
			var err error
			if verb == "outcome" {
				prior, err = a.svc.Answer(t.Context(), answer)
				require.NoError(t, err)
			}
			shipAll(t, a, b)
			require.NoError(t, b.st.DeleteNode(t.Context(), "MTIX-1", true, "admin"))
			root := deleteEventOf(t, b, "MTIX-1")
			before := len(a.pending(t, model.OpComment))
			a.svc.beforeWrite = func() {
				a.svc.beforeWrite = nil
				if verb == "direct" {
					require.NoError(t, a.st.DeleteNode(t.Context(), "MTIX-1.1", false, "admin"))
				} else {
					a.apply(t, root)
				}
			}
			switch verb {
			case "outcome":
				_, err = a.svc.Outcome(t.Context(), OutcomeRequest{Ref: id, Author: "agent-a", RequestKey: "result-1", Answer: prior.EventID, Result: "applied"})
			case "withdraw":
				_, err = a.svc.Withdraw(t.Context(), WithdrawRequest{Ref: id, Author: "agent-a", RequestKey: "withdraw-1", Withdraw: model.DecisionWithdraw{ReasonCode: "other"}})
			default:
				_, err = a.svc.Answer(t.Context(), answer)
			}
			wantCode(t, err, DecisionTicketDeletedCode)
			require.Len(t, a.pending(t, model.OpComment), before)
			if verb == "answer" {
				require.True(t, inboxHas(t, a.st, "founder", id))
			}
		})
	}
}

func TestDecisionRaise_RetryKeyBeforeCurrentContent(t *testing.T) {
	svc, _, path := twoProcessBoard(t, DecisionConfig{})
	_, err := raiseAs(svc, "k1", "gate", "Start?")
	require.NoError(t, err)
	current, err := raiseAs(svc, "k2", "gate", "Finish?")
	require.NoError(t, err)
	_, err = raiseAs(svc, "k1", "gate", "Finish?")
	wantCode(t, err, DecisionInvalidInput)
	repeat, err := raiseAs(svc, "k3", "gate", "Finish?")
	require.NoError(t, err)
	require.Equal(t, current.EventID, repeat.EventID)
	require.Equal(t, 2, journalKinds(t, path, "request"))
}

func TestDecisionWriteUnrelatedDeletes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		deletes int
	}{{"once", 1}, {"every attempt", 3}} {
		t.Run(tc.name, func(t *testing.T) {
			others := []string{"MTIX-2", "MTIX-3", "MTIX-4"}
			a, _ := twoReplicas(t, "MTIX-1", "MTIX-2", "MTIX-3", "MTIX-4")
			id := a.raise(t, "MTIX-1", "raise-1")
			attempts := 0
			a.svc.beforeWrite = func() {
				attempts++
				if attempts <= tc.deletes {
					require.NoError(t, a.st.DeleteNode(t.Context(), others[attempts-1], false, "admin"))
				}
			}
			_, err := a.svc.Answer(t.Context(), AnswerRequest{Ref: id, Author: "founder", RequestKey: "answer-1", Answer: okAnswer("approve")})
			if tc.deletes == 1 {
				require.NoError(t, err)
				require.Equal(t, 2, attempts)
				require.Len(t, a.pending(t, model.OpComment), 2)
				require.False(t, inboxHas(t, a.st, "founder", id))
				return
			}
			wantCode(t, err, DecisionBusy)
			require.ErrorContains(t, err, "the board changed during all 3 write attempts")
			require.Equal(t, 3, attempts)
			require.Len(t, a.pending(t, model.OpComment), 1)
			require.True(t, inboxHas(t, a.st, "founder", id))
		})
	}
}
