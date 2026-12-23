// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// TestDecisionAddressSurvivesChange_MTIX_219_69 pins that the full id opens the
// same decision before and after it is answered and closed, and after its
// ticket gets another number or is deleted.
func TestDecisionAddressSurvivesChange_MTIX_219_69(t *testing.T) {
	svc, st := realDecisionService(t, DecisionConfig{})
	id := raiseReal(t, svc, "k1", "Merge it?").EventID
	other := raiseReal(t, svc, "k2", "Ship it?").EventID
	opens := func(state DecisionState) {
		t.Helper()
		view, err := svc.Show(t.Context(), id, "")
		require.NoError(t, err)
		require.Equal(t, id, view.ID)
		require.Equal(t, "Merge it?", view.Request.Question)
		require.Equal(t, state, view.Card.State)
	}
	opens(DecisionOpen)

	answer, err := ans(svc, id, "founder", "a1", okAnswer("approve"))
	require.NoError(t, err)
	opens(DecisionAnswered)
	_, err = svc.Outcome(t.Context(), OutcomeRequest{Ref: id, Author: "agent-a", RequestKey: "o1", Answer: answer.EventID, Result: "applied"})
	require.NoError(t, err)
	opens(DecisionApplied)

	require.NoError(t, st.RenumberSubtree(t.Context(), "MTIX-1", 9))
	opens(DecisionApplied)

	require.NoError(t, st.DeleteNode(t.Context(), "MTIX-9", false, "admin"))
	for _, ref := range []string{id, other} {
		view, err := svc.Show(t.Context(), ref, "")
		require.NoError(t, err, "a deleted ticket does not take the decision from its address")
		require.Equal(t, ref, view.ID)
	}
}

// TestDecisionAddressNotOnThisBoard_MTIX_219_69 pins that an id this board
// does not hold, or one that is no id at all, is never answered with a card.
func TestDecisionAddressNotOnThisBoard_MTIX_219_69(t *testing.T) {
	svc, _ := realDecisionService(t, DecisionConfig{})
	elsewhere, _ := realDecisionService(t, DecisionConfig{})
	id := raiseReal(t, svc, "k1", "Merge it?").EventID
	foreign := raiseReal(t, elsewhere, "k1", "Merge it?").EventID
	require.NotEqual(t, id, foreign)

	for name, ref := range map[string]string{
		"id of another board": foreign,
		"longer than the id":  id + "0",
		"end of the id":       id[len(id)-12:],
		"prefix too short":    id[:7],
		"word of the page":    "history",
		"wildcard":            "%",
		"wildcards":           strings.Repeat("_", len(id)),
		"wildcard prefix":     id[:8] + "%",
		"quote":               "' OR 1=1 --",
		"path":                "../../etc/passwd",
		"space":               id + " ",
		"empty":               "",
	} {
		t.Run(name, func(t *testing.T) {
			view, err := svc.Show(t.Context(), ref, "")
			wantCode(t, err, DecisionNotFound)
			require.Empty(t, view.ID)
		})
	}

	_, err := svc.Withdraw(t.Context(), WithdrawRequest{Ref: id, Author: "agent-a", RequestKey: "w1", Withdraw: model.DecisionWithdraw{ReasonCode: "moot"}})
	require.NoError(t, err)
	view, err := svc.Show(t.Context(), DecisionShortID(id), "")
	require.NoError(t, err)
	require.Equal(t, id, view.ID, "a unique short id leads to the full id, also of a closed decision")
}
