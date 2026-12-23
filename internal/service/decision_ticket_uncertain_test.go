// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
)

// MTIX-219.16: each fix that the decisions doctor rows print works as printed,
// and what a text says is refused is refused.

// raiseKeyed raises on ticket with a request key and a decision key ("" for none).
func (r decisionReplica) raiseKeyed(t *testing.T, ticket, requestKey, key string) string {
	t.Helper()
	req := baseRequest()
	req.Key = key
	res, err := r.svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: ticket, To: "founder", RequestKey: requestKey, Request: req})
	require.NoError(t, err)
	require.False(t, res.Idempotent)
	return res.EventID
}

func (r decisionReplica) withdraw(id string) error {
	_, err := r.svc.Withdraw(context.Background(), WithdrawRequest{Ref: id, Author: "agent-a", RequestKey: "w1", Withdraw: model.DecisionWithdraw{ReasonCode: "moot"}})
	return err
}

// dropLocally soft-deletes the ticket's row with no journal event, so the
// ticket is gone on this replica while the predicate stays false (a miss).
func (r decisionReplica) dropLocally(t *testing.T, ticket string) {
	t.Helper()
	_, err := r.st.WriteDB().ExecContext(context.Background(), `UPDATE nodes SET deleted_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339), ticket)
	require.NoError(t, err)
}

// matchByPath gives a the uid-less delete of an earlier task that held the
// ticket's path, so a live ticket's card closes by path.
func matchByPath(t *testing.T, a, b decisionReplica, ticket string) {
	t.Helper()
	require.NoError(t, b.st.DeleteNode(context.Background(), ticket, false, "admin"))
	journalOnly(t, a, legacy(deleteEventOf(t, b, ticket), true))
}

func requireUncertain(t *testing.T, r decisionReplica, ids ...string) DoctorResult {
	t.Helper()
	row, unsure := doctorRow(t, r, DecisionDoctorTicketUncertainID)
	require.ElementsMatch(t, ids, unsure)
	return row
}

func TestDecisionUncertain_PathMatchFix_RaiseOnSameTicketWorks(t *testing.T) {
	ctx := context.Background()
	a, b := twoReplicas(t, "MTIX-1")
	id := a.raiseKeyed(t, "MTIX-1", "rk1", "k1")
	matchByPath(t, a, b, "MTIX-1")
	requireTicketDeleted(t, a.card(t, id), true)
	require.Equal(t, decisionUncertainPathFix, requireUncertain(t, a, id).Fix)

	// What the text says is refused.
	wantCode(t, a.withdraw(id), DecisionTicketDeletedCode)
	wantCode(t, a.svc.SetAside(ctx, id, "founder"), DecisionInvalidInput)

	// The old request key does not help: the ticket snapshot changed.
	req := baseRequest()
	req.Key = "k1"
	_, err := a.svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "rk1", Request: req})
	wantCode(t, err, DecisionInvalidInput)

	// The printed fix: the same ticket, this board, a new request key.
	again := a.raiseKeyed(t, "MTIX-1", "rk2", "k1")
	require.Equal(t, DecisionOpen, a.card(t, again).card.State)
	requireUncertain(t, a, id) // the closed card stays listed, the new one is not
}

func TestDecisionUncertain_MissFix_SameDecisionKeyOnLiveTicketReplacesCard(t *testing.T) {
	a, _ := twoReplicas(t, "MTIX-1", "MTIX-2")
	id := a.raiseKeyed(t, "MTIX-1", "rk1", "k1")
	a.dropLocally(t, "MTIX-1")
	require.Equal(t, decisionUncertainMissFix, requireUncertain(t, a, id).Fix)

	again := a.raiseKeyed(t, "MTIX-2", "rk2", "k1")

	require.Equal(t, DecisionSuperseded, a.card(t, id).card.State, "the decision key replaces the card across tickets")
	require.Equal(t, DecisionOpen, a.card(t, again).card.State)
	require.Equal(t, DoctorPass, requireUncertain(t, a).Status)
}

func TestDecisionUncertain_MissWithoutDecisionKey_OldCardStaysListed(t *testing.T) {
	a, _ := twoReplicas(t, "MTIX-1", "MTIX-2")
	id := a.raiseKeyed(t, "MTIX-1", "rk1", "")
	a.dropLocally(t, "MTIX-1")

	again := a.raiseKeyed(t, "MTIX-2", "rk2", "")

	require.Equal(t, DecisionOpen, a.card(t, again).card.State)
	require.Equal(t, DecisionOpen, a.card(t, id).card.State)
	requireUncertain(t, a, id)
}

func TestDecisionUncertain_MissFix_SetAsideAcceptedAndCardStaysListed(t *testing.T) {
	a, _ := twoReplicas(t, "MTIX-1")
	id := a.raiseKeyed(t, "MTIX-1", "rk1", "k1")
	a.dropLocally(t, "MTIX-1")

	require.NoError(t, a.svc.SetAside(context.Background(), id, "founder"))

	l := a.card(t, id)
	require.Equal(t, DecisionOpen, l.card.State)
	require.Len(t, l.rec.Acks, 1)
	require.Equal(t, "set_aside", l.rec.Acks[0].Kind)
	requireUncertain(t, a, id)
}

// The miss text offers no withdraw: it is refused where the card is listed,
// and one written on a board that still holds the ticket does not arrive.
func TestDecisionUncertain_Miss_WithdrawDoesNotCloseCard(t *testing.T) {
	a, b := twoReplicas(t, "MTIX-1")
	id := a.raiseKeyed(t, "MTIX-1", "rk1", "k1")
	shipAll(t, a, b)
	a.markPushed(t)
	a.dropLocally(t, "MTIX-1")

	wantCode(t, a.withdraw(id), DecisionNotFound)

	require.NoError(t, b.withdraw(id))
	require.Equal(t, DecisionWithdrawn, b.card(t, id).card.State)
	sent := b.pending(t, model.OpComment)
	require.Len(t, sent, 1)
	require.Error(t, a.tryApply(sent[0]), "the ticket has no live row here: a pull quarantines the withdraw")
	require.Equal(t, DecisionOpen, a.card(t, id).card.State)
	requireUncertain(t, a, id)
}

func TestDecisionUncertain_BothKinds_PrintBothFixesWithTheirKind(t *testing.T) {
	a, b := twoReplicas(t, "MTIX-1", "MTIX-2")
	path := a.raiseKeyed(t, "MTIX-1", "rk1", "k1")
	miss := a.raiseKeyed(t, "MTIX-2", "rk2", "k2")
	matchByPath(t, a, b, "MTIX-1")
	a.dropLocally(t, "MTIX-2")

	require.Equal(t, "ticket_gone_locally_predicate_false: "+decisionUncertainMissFix+"; matched_by_path_ticket_live: "+decisionUncertainPathFix,
		requireUncertain(t, a, path, miss).Fix)
}

func TestDecisionDeletedTicket_Fix_RaiseOnALiveTicketWorks(t *testing.T) {
	a, b := twoReplicas(t, "MTIX-1", "MTIX-2")
	id := a.raiseKeyed(t, "MTIX-1", "rk1", "k1")
	require.NoError(t, b.st.DeleteNode(context.Background(), "MTIX-1", false, "admin"))
	a.apply(t, deleteEventOf(t, b, "MTIX-1"))
	row, ids := doctorRow(t, a, DecisionDoctorDeletedTicketID)
	require.Equal(t, []string{id}, ids)
	require.Equal(t, decisionDeletedTicketFix, row.Fix)

	again := a.raiseKeyed(t, "MTIX-2", "rk2", "k1")
	require.Equal(t, DecisionOpen, a.card(t, again).card.State)
}

// A card that cannot be read stops the rows with its own error; doctor never
// reports on part of the decisions (review F4).
func TestDecisionDoctor_UnreadableCard_ReturnsTheError(t *testing.T) {
	a, _ := twoReplicas(t, "MTIX-1")
	a.raiseKeyed(t, "MTIX-1", "rk1", "k1")
	_, err := a.st.WriteDB().ExecContext(context.Background(), `DROP TABLE decision_acks`)
	require.NoError(t, err)

	rows, err := a.svc.Doctor(context.Background())
	require.ErrorContains(t, err, "read decision acks")
	require.Nil(t, rows)
}
