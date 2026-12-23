// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// MTIX-219.16 (ADR-008 section 3.5, A11): decisions on deleted tickets, end to
// end on real stores. Two replicas exchange journal events through
// IdempotentApply, the same entry point a pull uses.

type decisionReplica struct {
	svc *DecisionService
	st  *sqlite.Store
}

func newDecisionReplica(t *testing.T, name string) decisionReplica {
	t.Helper()
	st, err := sqlite.New(filepath.Join(t.TempDir(), name+".db"), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	svc, err := NewDecisionService(NewSQLiteDecisionStore(st), DecisionConfig{Now: func() time.Time { return time.Now().UTC() }})
	require.NoError(t, err)
	return decisionReplica{svc: svc, st: st}
}

func (r decisionReplica) node(t *testing.T, id string) {
	t.Helper()
	now := time.Now().UTC()
	require.NoError(t, r.st.CreateNode(context.Background(), &model.Node{ID: id, Project: "MTIX", Title: "t " + id, Status: model.StatusOpen,
		NodeType: model.NodeTypeEpic, Priority: model.PriorityMedium, Weight: 1, CreatedAt: now, UpdatedAt: now, ContentHash: "h-" + id}))
}

func (r decisionReplica) raise(t *testing.T, ticket, key string) string {
	t.Helper()
	req := baseRequest()
	req.Question = "Merge " + key + "?"
	res, err := r.svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: ticket, To: "founder", RequestKey: key, Request: req})
	require.NoError(t, err)
	return res.EventID
}

func (r decisionReplica) card(t *testing.T, id string) loaded {
	t.Helper()
	l, err := r.svc.loadByID(context.Background(), id)
	require.NoError(t, err)
	return l
}

// pending returns the replica's local, unpushed events: what a push would send.
func (r decisionReplica) pending(t *testing.T, op model.OpType) []*model.SyncEvent {
	t.Helper()
	all, err := r.st.ReadPendingEvents(context.Background(), 10000)
	require.NoError(t, err)
	var out []*model.SyncEvent
	for _, e := range all {
		if op == "" || e.OpType == op {
			out = append(out, e)
		}
	}
	return out
}

// tryApply delivers one event to the replica as a pull does.
func (r decisionReplica) tryApply(e *model.SyncEvent) error {
	return r.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		return sqlite.IdempotentApply(context.Background(), tx, e)
	})
}

// apply delivers events that must apply cleanly.
func (r decisionReplica) apply(t *testing.T, events ...*model.SyncEvent) {
	t.Helper()
	for _, e := range events {
		require.NoError(t, r.tryApply(e), "apply %s %s", e.OpType, e.NodeID)
	}
}

// markPushed marks every local event as on the hub, as after a push, so a
// peer's id-keyed event can name the task (MTIX-95.37).
func (r decisionReplica) markPushed(t *testing.T) {
	t.Helper()
	_, err := r.st.WriteDB().ExecContext(context.Background(), `UPDATE sync_events SET sync_status = 'pushed' WHERE sync_status = 'pending'`)
	require.NoError(t, err)
}

// shipAll delivers every local event of from to to.
func shipAll(t *testing.T, from, to decisionReplica) { t.Helper(); to.apply(t, from.pending(t, "")...) }

func deleteEventOf(t *testing.T, r decisionReplica, nodeID string) *model.SyncEvent {
	t.Helper()
	for _, e := range r.pending(t, model.OpDelete) {
		if e.NodeID == nodeID {
			c := *e
			return &c
		}
	}
	t.Fatalf("no delete event for %s", nodeID)
	return nil
}

// legacy strips the A12 fields, as a 0.5.x or 0.6.0 binary emits it.
func legacy(e *model.SyncEvent, uidless bool) *model.SyncEvent {
	e.Payload = json.RawMessage(`{}`)
	if uidless {
		e.UID = ""
	}
	return e
}

// journalOnly records an event in the journal without applying it to nodes: a
// peer's delete of an earlier task that held the path (renumber, MTIX-28 reuse).
func journalOnly(t *testing.T, r decisionReplica, e *model.SyncEvent) {
	t.Helper()
	_, err := r.st.WriteDB().ExecContext(context.Background(), `INSERT INTO sync_events
		(event_id, project_prefix, node_id, uid, op_type, payload, wall_clock_ts, lamport_clock, vector_clock, author_id, author_machine_hash, sync_status, created_at)
		VALUES (?, 'MTIX', ?, ?, 'delete', ?, ?, ?, '{}', 'peer', 'peer-hash', 'applied', ?)`,
		e.EventID, e.NodeID, e.UID, string(e.Payload), e.WallClockTS, e.LamportClock, time.Now().UTC().Format(time.RFC3339Nano))
	require.NoError(t, err)
	require.NoError(t, r.st.ReindexDecisions(context.Background()))
}

func requireTicketDeleted(t *testing.T, l loaded, byPath bool) {
	t.Helper()
	require.Equal(t, DecisionInvalid, l.card.State)
	require.Equal(t, "ticket_deleted", l.card.InvalidReason)
	require.Equal(t, byPath, l.card.TicketMatchedByPath)
}

func doctorRow(t *testing.T, r decisionReplica, id string) (DoctorResult, []string) {
	t.Helper()
	rows, err := r.svc.Doctor(context.Background())
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, DecisionDoctorDeletedTicketID, rows[0].ID)
	require.Equal(t, DecisionDoctorTicketUncertainID, rows[1].ID)
	for _, row := range rows {
		if row.ID != id {
			continue
		}
		raw, err := json.Marshal(row.Data["decisions"])
		require.NoError(t, err)
		var cards []DecisionDoctorCard
		require.NoError(t, json.Unmarshal(raw, &cards))
		ids := make([]string, 0, len(cards))
		for _, c := range cards {
			ids = append(ids, c.ID)
		}
		return row, ids
	}
	t.Fatalf("no doctor row %s", id)
	return DoctorResult{}, nil
}

// twoReplicas returns A and B sharing the given tickets (same uids).
func twoReplicas(t *testing.T, tickets ...string) (decisionReplica, decisionReplica) {
	t.Helper()
	a, b := newDecisionReplica(t, "a"), newDecisionReplica(t, "b")
	for _, id := range tickets {
		a.node(t, id)
	}
	shipAll(t, a, b)
	a.markPushed(t)
	return a, b
}

func TestDecisionDeletedTicket_DeleteOnB_AnswerOnA_SyncBothWays(t *testing.T) {
	a, b := twoReplicas(t, "MTIX-1")
	id := a.raise(t, "MTIX-1", "k1")
	shipAll(t, a, b)
	a.markPushed(t)
	require.NoError(t, b.st.DeleteNode(context.Background(), "MTIX-1", false, "admin"))

	// A answers before it sees the delete; the answer is written.
	first, err := a.svc.Answer(context.Background(), AnswerRequest{Ref: id, Author: "founder", RequestKey: "a1", Answer: okAnswer("approve")})
	require.NoError(t, err)
	// B no longer holds the ticket: the pull refuses A's answer (quarantine,
	// retried on every sync), and B folds the card invalid without it.
	answers := a.pending(t, model.OpComment)
	require.Len(t, answers, 1)
	require.Error(t, b.tryApply(answers[0]))
	a.apply(t, deleteEventOf(t, b, "MTIX-1"))

	for name, r := range map[string]decisionReplica{"author A": a, "deleter B": b} {
		requireTicketDeleted(t, r.card(t, id), false)
		row, ids := doctorRow(t, r, DecisionDoctorDeletedTicketID)
		require.Equal(t, DoctorWarn, row.Status, name)
		require.Equal(t, []string{id}, ids, name)
		require.Contains(t, row.Fix, "suppress the quarantined event", name)
		require.NotContains(t, strings.ToLower(row.Fix), "undelete", name)
	}
	_, err = a.svc.Answer(context.Background(), AnswerRequest{Ref: id, Author: "founder", RequestKey: "a2", Answer: okAnswer("approve")})
	wantCode(t, err, DecisionTicketDeletedCode)
	_, err = a.svc.Outcome(context.Background(), OutcomeRequest{Ref: id, Author: "agent-a", RequestKey: "o1", Answer: first.EventID, Result: "applied"})
	wantCode(t, err, DecisionTicketDeletedCode)
	_, err = a.svc.Withdraw(context.Background(), WithdrawRequest{Ref: id, Author: "agent-a", RequestKey: "w1", Withdraw: model.DecisionWithdraw{ReasonCode: "moot"}})
	wantCode(t, err, DecisionTicketDeletedCode)
}

func TestDecisionDeletedTicket_CascadeAndNonCascadeParentDeletes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cascade bool
		want    DecisionState
	}{{"cascade true closes the child's card", true, DecisionInvalid}, {"cascade false leaves it open", false, DecisionOpen}} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := twoReplicas(t, "MTIX-1", "MTIX-1.1")
			id := a.raise(t, "MTIX-1.1", "k1")
			shipAll(t, a, b)
			require.NoError(t, b.st.DeleteNode(context.Background(), "MTIX-1", true, "admin"))
			root := deleteEventOf(t, b, "MTIX-1")
			root.Payload = json.RawMessage(fmt.Sprintf(`{"path":"MTIX-1","cascade":%t}`, tc.cascade))
			a.apply(t, root) // sync deletes do not cascade: A keeps MTIX-1.1 live

			l := a.card(t, id)
			require.Equal(t, tc.want, l.card.State)
			require.False(t, l.card.TicketMatchedByPath)
		})
	}
}

func TestDecisionDeletedTicket_LegacyDeleteCountsAsSelfOnly(t *testing.T) {
	a, b := twoReplicas(t, "MTIX-1", "MTIX-1.1")
	child := a.raise(t, "MTIX-1.1", "k1")
	parent := a.raise(t, "MTIX-1", "k2")
	require.NoError(t, b.st.DeleteNode(context.Background(), "MTIX-1", true, "admin"))
	a.apply(t, legacy(deleteEventOf(t, b, "MTIX-1"), false))

	require.Equal(t, DecisionOpen, a.card(t, child).card.State, "a legacy ancestor delete is self only")
	requireTicketDeleted(t, a.card(t, parent), false)
}

func TestDecisionDeletedTicket_LocalUndeleteHasNoEffect(t *testing.T) {
	a, _ := twoReplicas(t, "MTIX-1")
	id := a.raise(t, "MTIX-1", "k1")
	require.NoError(t, a.st.DeleteNode(context.Background(), "MTIX-1", false, "admin"))
	require.NoError(t, a.st.UndeleteNode(context.Background(), "MTIX-1"))

	requireTicketDeleted(t, a.card(t, id), false)
	_, ids := doctorRow(t, a, DecisionDoctorDeletedTicketID)
	require.Equal(t, []string{id}, ids)
	_, unsure := doctorRow(t, a, DecisionDoctorTicketUncertainID)
	require.Empty(t, unsure, "a restored ticket is not a false positive: the match was by uid")
}

func TestDecisionDeletedTicket_GCOfCascadeDeletedParentKeepsCardInvalid(t *testing.T) {
	a, b := twoReplicas(t, "MTIX-1", "MTIX-1.1")
	id := a.raise(t, "MTIX-1.1", "k1")
	require.NoError(t, b.st.DeleteNode(context.Background(), "MTIX-1", true, "admin"))
	a.apply(t, deleteEventOf(t, b, "MTIX-1")) // A keeps MTIX-1.1 live
	require.NoError(t, a.st.PurgeDeletedNode(context.Background(), "MTIX-1"))

	l := a.card(t, id)
	requireTicketDeleted(t, l, false)
	require.False(t, l.rec.TicketMissing, "the child is live on A")
}

func TestDecisionDeletedTicket_ProjectionDriftOnlySetsTicketMissing(t *testing.T) {
	a, _ := twoReplicas(t, "MTIX-1")
	id := a.raise(t, "MTIX-1", "k1")
	_, err := a.st.WriteDB().ExecContext(context.Background(), `DELETE FROM nodes WHERE id = 'MTIX-1'`)
	require.NoError(t, err)

	l := a.card(t, id)
	require.Equal(t, DecisionOpen, l.card.State)
	require.True(t, l.rec.TicketMissing)
	_, ids := doctorRow(t, a, DecisionDoctorDeletedTicketID)
	require.Empty(t, ids)
	row, unsure := doctorRow(t, a, DecisionDoctorTicketUncertainID)
	require.Equal(t, []string{id}, unsure, "an open card whose ticket is gone locally while the predicate is false is a miss")
	require.Equal(t, DoctorWarn, row.Status)
}

func TestDecisionDeletedTicket_LegacyUIDLessDeleteMatchedByPath(t *testing.T) {
	a, b := twoReplicas(t, "MTIX-1")
	id := a.raise(t, "MTIX-1", "k1")
	require.NoError(t, b.st.DeleteNode(context.Background(), "MTIX-1", false, "admin"))
	a.apply(t, legacy(deleteEventOf(t, b, "MTIX-1"), true))

	requireTicketDeleted(t, a.card(t, id), true)
	_, unsure := doctorRow(t, a, DecisionDoctorTicketUncertainID)
	require.Empty(t, unsure, "the ticket is deleted locally too: not a false positive")
}

// sameTicketDifferentUIDs gives A and B their own MTIX-1 with the given uids,
// as two replicas that each minted a uid (backfill or create) for the same task.
func sameTicketDifferentUIDs(t *testing.T, uidA, uidB string) (decisionReplica, decisionReplica) {
	t.Helper()
	a, b := newDecisionReplica(t, "a"), newDecisionReplica(t, "b")
	for r, uid := range map[decisionReplica]string{a: uidA, b: uidB} {
		r.node(t, "MTIX-1")
		_, err := r.st.WriteDB().ExecContext(context.Background(), `UPDATE nodes SET uid = ? WHERE id = 'MTIX-1'`, uid)
		require.NoError(t, err)
	}
	return a, b
}

func backfillUID(t *testing.T) string {
	t.Helper()
	u, err := model.NewBackfillUID()
	require.NoError(t, err)
	return u
}

func TestDecisionDeletedTicket_DivergentBackfillUIDsMatchedByPath(t *testing.T) {
	a, b := sameTicketDifferentUIDs(t, backfillUID(t), backfillUID(t))
	id := a.raise(t, "MTIX-1", "k1")
	require.NoError(t, b.st.DeleteNode(context.Background(), "MTIX-1", false, "admin"))
	journalOnly(t, a, deleteEventOf(t, b, "MTIX-1"))

	requireTicketDeleted(t, a.card(t, id), true)
}

func TestDecisionDeletedTicket_AdoptionAfterRaise(t *testing.T) {
	t.Run("a backfill uid on either side is matched by path", func(t *testing.T) {
		a, b := sameTicketDifferentUIDs(t, "01890000-0000-7000-8000-00000000000a", backfillUID(t))
		id := a.raise(t, "MTIX-1", "k1")
		require.NoError(t, b.st.DeleteNode(context.Background(), "MTIX-1", false, "admin"))
		journalOnly(t, a, deleteEventOf(t, b, "MTIX-1"))
		requireTicketDeleted(t, a.card(t, id), true)
	})
	t.Run("two non-backfill uids miss and doctor lists the card", func(t *testing.T) {
		a, b := sameTicketDifferentUIDs(t, "01890000-0000-7000-8000-00000000000a", "01890000-0000-7000-8000-00000000000b")
		id := a.raise(t, "MTIX-1", "k1")
		require.NoError(t, b.st.DeleteNode(context.Background(), "MTIX-1", false, "admin"))
		journalOnly(t, a, deleteEventOf(t, b, "MTIX-1"))
		_, err := a.st.WriteDB().ExecContext(context.Background(), `UPDATE nodes SET deleted_at = ? WHERE id = 'MTIX-1'`, time.Now().UTC().Format(time.RFC3339))
		require.NoError(t, err)

		require.Equal(t, DecisionOpen, a.card(t, id).card.State)
		row, unsure := doctorRow(t, a, DecisionDoctorTicketUncertainID)
		require.Equal(t, []string{id}, unsure)
		require.Equal(t, decisionUncertainMissFix, row.Fix)
	})
}

// TestDecisionDeletedTicket_PathFalsePositiveAndReraise: an earlier task that
// held MTIX-1 was deleted uid-less on a peer; the delete reaches A after the
// raise. The live card closes by path, doctor lists it, and a re-raise works.
func TestDecisionDeletedTicket_PathFalsePositiveAndReraise(t *testing.T) {
	a, b := twoReplicas(t, "MTIX-1")
	id := a.raise(t, "MTIX-1", "k1")
	require.NoError(t, b.st.DeleteNode(context.Background(), "MTIX-1", false, "admin"))
	journalOnly(t, a, legacy(deleteEventOf(t, b, "MTIX-1"), true))

	l := a.card(t, id)
	requireTicketDeleted(t, l, true)
	require.False(t, l.rec.TicketMissing, "the ticket is live on A")
	row, unsure := doctorRow(t, a, DecisionDoctorTicketUncertainID)
	require.Equal(t, []string{id}, unsure)
	require.Equal(t, DoctorWarn, row.Status)

	again := a.raise(t, "MTIX-1", "k2")
	require.Equal(t, DecisionOpen, a.card(t, again).card.State, "the raiser holds the delete, so path_match masks it")
	require.False(t, a.card(t, again).req.Payload.Ticket.PathMatch[0])
}

func TestDecisionDeletedTicket_RenameToAfterPathMatchAgreesWithRebuild(t *testing.T) {
	a, b := twoReplicas(t, "MTIX-1")
	id := a.raise(t, "MTIX-1", "k1")
	require.NoError(t, b.st.DeleteNode(context.Background(), "MTIX-1", false, "admin"))
	a.apply(t, legacy(deleteEventOf(t, b, "MTIX-1"), true))
	requireTicketDeleted(t, a.card(t, id), true)

	_, err := sqlite.RenameTo(context.Background(), a.st, t.TempDir(), "NEW")
	require.NoError(t, err)
	incremental := a.card(t, id).card
	require.NoError(t, a.st.ReindexDecisions(context.Background()))
	rebuilt := a.card(t, id).card
	require.Equal(t, rebuilt.State, incremental.State)
	require.Equal(t, rebuilt.TicketMatchedByPath, incremental.TicketMatchedByPath)
}

func TestDecisionDeletedTicket_ChainLongerThan64IsTruncated(t *testing.T) {
	a, b := newDecisionReplica(t, "a"), newDecisionReplica(t, "b")
	id := "MTIX-1"
	a.node(t, id)
	for range 65 {
		id += ".1"
		a.node(t, id)
	}
	shipAll(t, a, b)
	card := a.raise(t, id, "k1")
	ticket := a.card(t, card).req.Payload.Ticket
	require.True(t, ticket.Truncated)
	require.Len(t, ticket.Ancestors, 64)

	require.NoError(t, b.st.DeleteNode(context.Background(), "MTIX-1", true, "admin"))
	a.apply(t, deleteEventOf(t, b, "MTIX-1"))
	require.Equal(t, DecisionOpen, a.card(t, card).card.State, "a cascade beyond the nearest 64 ancestors never matches")
}

func TestDecisionDeletedTicket_MissingLinkMatchedByPath(t *testing.T) {
	a, b := twoReplicas(t, "MTIX-1", "MTIX-1.1")
	// gc purged MTIX-1 on A while MTIX-1.1 stayed live (a remote cascade).
	_, err := a.st.WriteDB().ExecContext(context.Background(), `DELETE FROM nodes WHERE id = 'MTIX-1'`)
	require.NoError(t, err)
	id := a.raise(t, "MTIX-1.1", "k1")
	ticket := a.card(t, id).req.Payload.Ticket
	require.Equal(t, []string{""}, ticket.Ancestors, "a missing link is recorded with an empty uid")
	require.Equal(t, "MTIX-1", ticket.Paths[1])

	require.NoError(t, b.st.DeleteNode(context.Background(), "MTIX-1", true, "admin"))
	journalOnly(t, a, deleteEventOf(t, b, "MTIX-1"))
	requireTicketDeleted(t, a.card(t, id), true)
}

func TestDecisionDoctor_NoDecisionsPass(t *testing.T) {
	a, _ := twoReplicas(t, "MTIX-1")
	a.raise(t, "MTIX-1", "k1")
	for _, id := range []string{DecisionDoctorDeletedTicketID, DecisionDoctorTicketUncertainID} {
		row, ids := doctorRow(t, a, id)
		require.Equal(t, DoctorPass, row.Status, id)
		require.Empty(t, ids, id)
	}
}

// TestDecisionDoctor_DeletedRowListsOnlyTicketDeleted: decisions.deleted-ticket
// lists the cards invalid because their ticket was deleted, not every invalid
// card; a malformed or unsupported card has its own cause and fix (prereview
// S2, mutant D2).
func TestDecisionDoctor_DeletedRowListsOnlyTicketDeleted(t *testing.T) {
	svc, st := newTestDecisionService(t)
	deleted := seed(t, st, nil)
	unsupported := seed(t, st, nil)
	malformed := seed(t, st, nil)
	for i := range st.events {
		switch st.events[i].ID {
		case unsupported:
			st.events[i].DecodeErr = model.ErrDecisionUnsupported
		case malformed:
			st.events[i].DecodeErr = errors.New("bad payload")
		}
	}
	st.deleted = true

	rows, err := svc.Doctor(context.Background())
	require.NoError(t, err)
	require.Equal(t, DecisionDoctorDeletedTicketID, rows[0].ID)
	require.Equal(t, DoctorWarn, rows[0].Status)
	cards, ok := rows[0].Data["decisions"].([]DecisionDoctorCard)
	require.True(t, ok, rows[0].Data)
	ids := make([]string, 0, len(cards))
	for _, c := range cards {
		ids = append(ids, c.ID)
	}
	require.Equal(t, []string{deleted}, ids)
	for id, reason := range map[string]string{unsupported: "unsupported", malformed: "malformed"} {
		l, err := svc.loadByID(context.Background(), id)
		require.NoError(t, err)
		require.Equal(t, DecisionInvalid, l.card.State, reason)
		require.Equal(t, reason, l.card.InvalidReason)
	}
}
func TestDecisionAnswer_ConcurrentPulledDelete_RejectsDeletedTicket(t *testing.T) {
	for _, tc := range []struct {
		name, node string
		cascade    bool
	}{
		{"own", "MTIX-1.1", false}, {"ancestor", "MTIX-1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := twoReplicas(t, "MTIX-1", "MTIX-1.1", "MTIX-2")
			id := a.raise(t, "MTIX-1.1", "retry")
			shipAll(t, a, b)
			a.markPushed(t)
			viewer := a.card(t, id).req.To
			require.NoError(t, b.st.DeleteNode(t.Context(), tc.node, tc.cascade, "admin"))
			del := deleteEventOf(t, b, tc.node)
			a.svc.beforeWrite = func() { a.svc.beforeWrite = nil; a.apply(t, del) }
			_, err := a.svc.Answer(t.Context(), AnswerRequest{Ref: id, Author: viewer, RequestKey: "a1", Answer: okAnswer("approve")})
			require.Nil(t, a.svc.beforeWrite)
			wantCode(t, err, DecisionTicketDeletedCode)
			require.Empty(t, a.pending(t, model.OpComment))
		})
	}
}

func TestDecisionAnswer_UnrelatedDelete_DoesNotRetry(t *testing.T) {
	a, b := twoReplicas(t, "MTIX-1", "MTIX-2")
	id := a.raise(t, "MTIX-1", "watch")
	shipAll(t, a, b)
	viewer := a.card(t, id).req.To
	require.NoError(t, b.st.DeleteNode(t.Context(), "MTIX-2", false, "admin"))
	del := deleteEventOf(t, b, "MTIX-2")
	calls := 0
	a.svc.beforeWrite = func() {
		calls++
		if calls == 1 {
			a.apply(t, del)
		}
	}
	_, err := a.svc.Answer(t.Context(), AnswerRequest{Ref: id, Author: viewer, RequestKey: "first", Answer: okAnswer("approve")})
	require.NoError(t, err)
	require.Equal(t, 1, calls)
}

func TestDecisionAnswer_RenamedTicketDelete_StillMovesFence(t *testing.T) {
	a, _ := twoReplicas(t, "MTIX-1")
	id := a.raise(t, "MTIX-1", "watch")
	viewer := a.card(t, id).req.To
	_, err := sqlite.RenameTo(t.Context(), a.st, t.TempDir(), "NEW")
	require.NoError(t, err)
	a.svc.beforeWrite = func() {
		a.svc.beforeWrite = nil
		require.NoError(t, a.st.DeleteNode(t.Context(), "NEW-1", false, "admin"))
	}
	_, err = a.svc.Answer(t.Context(), AnswerRequest{Ref: id, Author: viewer, RequestKey: "first", Answer: okAnswer("approve")})
	require.Nil(t, a.svc.beforeWrite)
	wantCode(t, err, DecisionTicketDeletedCode)
}
