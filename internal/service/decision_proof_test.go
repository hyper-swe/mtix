// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

// MTIX-219.54 (ADR-008 sections 3.3 and 5.5): an answer counts as written on
// this replica only while its local row and its proof match what the journal
// holds. The numbers in the comments are the test list of the accepted change.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// applyDecisionEvent is how one transport applies a delivered event.
type applyDecisionEvent func(context.Context, *sql.Tx, *model.SyncEvent) error

// decisionRoutes are the two ways an event can come back after a discard.
func decisionRoutes(st *sqlite.Store) map[string]applyDecisionEvent {
	return map[string]applyDecisionEvent{"hub": sqlite.IdempotentApply, "relay": st.ApplyRelayEvent}
}

// pushDecisions plays a successful push. It returns what the hub then holds:
// the event with the given id, and all others in their order.
func pushDecisions(t *testing.T, st *sqlite.Store, id string) (one *model.SyncEvent, others []*model.SyncEvent) {
	t.Helper()
	events, err := st.ReadPendingEvents(t.Context(), 1000)
	require.NoError(t, err)
	proofExec(t, st, `UPDATE sync_events SET sync_status = 'pushed' WHERE sync_status = 'pending'`)
	for _, e := range events {
		if e.EventID == id {
			one = e
		} else {
			others = append(others, e)
		}
	}
	require.NotNil(t, one, "the event %s was not pending", id)
	return one, others
}

func deliverDecisions(t *testing.T, st *sqlite.Store, apply applyDecisionEvent, events ...*model.SyncEvent) {
	t.Helper()
	require.NoError(t, st.WithTx(t.Context(), func(tx *sql.Tx) error {
		for _, e := range events {
			delivered := *e
			if err := apply(t.Context(), tx, &delivered); err != nil {
				return err
			}
		}
		return nil
	}))
}

func proofExec(t *testing.T, st *sqlite.Store, query string, args ...any) {
	t.Helper()
	_, err := st.WriteDB().ExecContext(t.Context(), query, args...)
	require.NoError(t, err)
}

// proofRows renders a local table so two states can be compared exactly.
func proofRows(t *testing.T, st *sqlite.Store) string {
	t.Helper()
	var out string
	require.NoError(t, st.WriteDB().QueryRowContext(t.Context(), `SELECT COALESCE(group_concat(r, ';'), '') FROM
		(SELECT event_id||'|'||COALESCE(decision_sha256,'NULL')||'|'||COALESCE(request_sha256,'NULL') AS r
		 FROM decision_local_proofs ORDER BY event_id)`).Scan(&out))
	return out
}

func discardDecisions(t *testing.T, st *sqlite.Store) {
	t.Helper()
	require.NoError(t, sqlite.DiscardLocal(t.Context(), st, t.TempDir()))
}

// changedEvent is a copy of an event, same id and author, with an edited payload.
func changedEvent(t *testing.T, e *model.SyncEvent, edit func(payload, decision map[string]any)) *model.SyncEvent {
	t.Helper()
	var payload map[string]any
	require.NoError(t, json.Unmarshal(e.Payload, &payload))
	decision, ok := payload["decision"].(map[string]any)
	require.True(t, ok)
	edit(payload, decision)
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	changed := *e
	changed.Payload = raw
	return &changed
}

// answeredBoard is one request with the founder's answer, both pushed.
type answeredBoard struct {
	svc             *DecisionService
	st              *sqlite.Store
	id              string
	request, answer *model.SyncEvent
	others          []*model.SyncEvent // everything but the answer
}

func newAnsweredBoard(t *testing.T) answeredBoard {
	t.Helper()
	svc, st := realDecisionService(t, DecisionConfig{})
	id := raiseReal(t, svc, "k1", "Merge it?").EventID
	b := answeredBoard{svc: svc, st: st, id: id}
	b.answer, b.others = pushDecisions(t, st, answerReal(t, svc, id))
	for _, e := range b.others {
		if e.EventID == id {
			b.request = e
		}
	}
	require.NotNil(t, b.request)
	return b
}

func answerReal(t *testing.T, svc *DecisionService, id string) string {
	t.Helper()
	res, err := svc.Answer(t.Context(), AnswerRequest{Ref: id, Author: "founder", RequestKey: "a-" + id, Answer: okAnswer("approve")})
	require.NoError(t, err)
	return res.EventID
}

// founderFlags returns the founder's flags of a card that shows at least one
// answer. Without an answer no flag could be wrong.
func founderFlags(t *testing.T, svc *DecisionService, id string) *DecisionFlags {
	t.Helper()
	view, err := svc.Show(t.Context(), id, "founder")
	require.NoError(t, err)
	require.NotEmpty(t, view.Answers)
	require.NotNil(t, view.Flags)
	return view.Flags
}

func elsewhereFlag(t *testing.T, svc *DecisionService, id string) bool {
	t.Helper()
	return founderFlags(t, svc, id).AnsweredAsYouElsewhere
}

// redeliver discards the board and pulls it again with the given answer.
func (b answeredBoard) redeliver(t *testing.T, route string, answer *model.SyncEvent) {
	t.Helper()
	discardDecisions(t, b.st)
	deliverDecisions(t, b.st, sqlite.IdempotentApply, b.others...)
	deliverDecisions(t, b.st, decisionRoutes(b.st)[route], answer)
}

// Tests 1, 4, 15 and 25: after a discard only the unchanged decision objects
// count as the own answer, over the hub and over the relay.
func TestDecisionProof_RedeliveredCopies(t *testing.T) {
	cases := []struct {
		name    string
		edit    func(payload, decision map[string]any)
		flagged bool
	}{
		{"unchanged", func(_, _ map[string]any) {}, false},
		{"changed-comment-text", func(p, _ map[string]any) { p["body"] = "another text" }, false},
		{"changed-option", func(_, d map[string]any) { d["option"] = "amend" }, true},
		{"changed-note", func(_, d map[string]any) { d["note"] = "another note" }, true},
		{"added-member", func(_, d map[string]any) { d["extra"] = "x" }, true},
	}
	for _, route := range []string{"hub", "relay"} {
		for _, tc := range cases {
			t.Run(route+"/"+tc.name, func(t *testing.T) {
				b := newAnsweredBoard(t)
				require.False(t, elsewhereFlag(t, b.svc, b.id))
				b.redeliver(t, route, changedEvent(t, b.answer, tc.edit))
				require.Equal(t, tc.flagged, elsewhereFlag(t, b.svc, b.id))
			})
		}
	}
}

// Test 25, number form: 1.0 and 1 are the same canonical object.
func TestDecisionProof_OtherNumberForm_IsOwn(t *testing.T) {
	b := newAnsweredBoard(t)
	other := *b.answer
	other.Payload = json.RawMessage(strings.Replace(string(b.answer.Payload), `"v":1`, `"v":1.0`, 1))
	require.NotEqual(t, string(b.answer.Payload), string(other.Payload))
	b.redeliver(t, "hub", &other)
	require.False(t, elsewhereFlag(t, b.svc, b.id))
}

// Test 5: the same answer under a changed question or option label.
func TestDecisionProof_ChangedRequest_IsFlagged(t *testing.T) {
	edits := map[string]func(payload, decision map[string]any){
		"question": func(_, d map[string]any) { d["question"] = "Delete it?" },
		"label": func(_, d map[string]any) {
			d["options"].([]any)[0].(map[string]any)["label"] = "reject"
		},
	}
	for name, edit := range edits {
		t.Run(name, func(t *testing.T) {
			b := newAnsweredBoard(t)
			discardDecisions(t, b.st)
			pulled := append([]*model.SyncEvent{}, b.others...)
			for i, e := range pulled {
				if e.EventID == b.id {
					pulled[i] = changedEvent(t, b.request, edit)
				}
			}
			deliverDecisions(t, b.st, sqlite.IdempotentApply, append(pulled, b.answer)...)
			require.True(t, elsewhereFlag(t, b.svc, b.id))
		})
	}
}

// Tests 6, 7 and 17: the proof survives every discard, so the original is the
// own answer again, and a fresh write after a discard is own.
func TestDecisionProof_ChangedThenOriginal(t *testing.T) {
	b := newAnsweredBoard(t)
	before := proofRows(t, b.st)
	changed := changedEvent(t, b.answer, func(_, d map[string]any) { d["note"] = "changed" })
	for _, round := range []string{"first", "second"} {
		b.redeliver(t, "hub", changed)
		require.True(t, elsewhereFlag(t, b.svc, b.id), round)
		b.redeliver(t, "hub", b.answer)
		require.False(t, elsewhereFlag(t, b.svc, b.id), round)
		require.Equal(t, before, proofRows(t, b.st), round)
	}
	discardDecisions(t, b.st)
	require.NoError(t, b.st.CreateNode(t.Context(), &model.Node{ID: "MTIX-1", Project: "MTIX", Title: "t", Status: model.StatusOpen,
		NodeType: model.NodeTypeEpic, Priority: model.PriorityMedium, Weight: 1, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), ContentHash: "h"}))
	fresh := raiseReal(t, b.svc, "k2", "Again?").EventID
	answerReal(t, b.svc, fresh)
	require.False(t, elsewhereFlag(t, b.svc, fresh))
}

// Test 31: the answer is missing from the journal at the discard, the proof is
// there, and the original comes back.
func TestDecisionProof_MissingAtDiscard_ReturnsOwn(t *testing.T) {
	b := newAnsweredBoard(t)
	proofExec(t, b.st, `DELETE FROM decision_events WHERE event_id = ?`, b.answer.EventID)
	proofExec(t, b.st, `DELETE FROM sync_events WHERE event_id = ?`, b.answer.EventID)
	b.redeliver(t, "hub", b.answer)
	require.False(t, elsewhereFlag(t, b.svc, b.id))
}

// Test 2: an applied own answer pulled again raises no closed-without-you. The
// controls do raise it: another author's answer, and an own answer whose proof
// is gone.
func TestDecisionProof_AppliedAnswerPulledAgain(t *testing.T) {
	for author, closedWithout := range map[string]bool{"founder": false, "deputy": true} {
		t.Run(author, func(t *testing.T) {
			svc, st := realDecisionService(t, DecisionConfig{})
			require.NoError(t, st.CompleteDecisionCatchUp(t.Context(), false))
			req := baseRequest()
			req.Answerers = []string{"deputy"}
			raised, err := svc.Raise(t.Context(), RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "k1", Request: req})
			require.NoError(t, err)
			id := raised.EventID
			given, err := svc.Answer(t.Context(), AnswerRequest{Ref: id, Author: author, RequestKey: "a1", Answer: okAnswer("approve")})
			require.NoError(t, err)
			out, err := svc.Outcome(t.Context(), OutcomeRequest{Ref: id, Author: "agent-a", RequestKey: "o1", Answer: given.EventID, Result: "applied"})
			require.NoError(t, err)
			require.Equal(t, DecisionApplied, out.State)
			answer, others := pushDecisions(t, st, given.EventID)

			discardDecisions(t, st)
			deliverDecisions(t, st, sqlite.IdempotentApply, append(others, answer)...)
			require.Equal(t, closedWithout, founderFlags(t, svc, id).ClosedWithoutYourAnswer)
			proofExec(t, st, `DELETE FROM decision_local_proofs WHERE event_id = ?`, given.EventID)
			require.True(t, founderFlags(t, svc, id).ClosedWithoutYourAnswer)
		})
	}
}

// secondMachine is a separate store that pulled the given events.
func secondMachine(t *testing.T, events []*model.SyncEvent) (*DecisionService, *sqlite.Store) {
	t.Helper()
	st, err := sqlite.New(filepath.Join(t.TempDir(), "other.db"), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	deliverDecisions(t, st, sqlite.IdempotentApply, events...)
	svc, err := NewDecisionService(NewSQLiteDecisionStore(st), DecisionConfig{Now: func() time.Time { return time.Now().UTC() }})
	require.NoError(t, err)
	return svc, st
}

// Tests 3 and 26: an answer from another machine is flagged; beside an own
// answer it still sets the card flag.
func TestDecisionProof_AnswerFromOtherMachine(t *testing.T) {
	svc, st := realDecisionService(t, DecisionConfig{})
	id := raiseReal(t, svc, "k1", "Merge it?").EventID
	raised, err := st.ReadPendingEvents(t.Context(), 1000)
	require.NoError(t, err)
	other, otherStore := secondMachine(t, raised)
	foreign, _ := pushDecisions(t, otherStore, answerReal(t, other, id))

	deliverDecisions(t, st, sqlite.IdempotentApply, foreign)
	require.True(t, elsewhereFlag(t, svc, id), "only the foreign answer")

	own, ownStore := realDecisionService(t, DecisionConfig{})
	both := raiseReal(t, own, "k1", "Merge it?").EventID
	pulled, err := ownStore.ReadPendingEvents(t.Context(), 1000)
	require.NoError(t, err)
	second, secondStore := secondMachine(t, pulled)
	// Another request key, so the two answers are two events and not one echo.
	res, err := second.Answer(t.Context(), AnswerRequest{Ref: both, Author: "founder", RequestKey: "from-elsewhere", Answer: okAnswer("approve")})
	require.NoError(t, err)
	late, _ := pushDecisions(t, secondStore, res.EventID)
	answerReal(t, own, both)
	require.False(t, elsewhereFlag(t, own, both))
	deliverDecisions(t, ownStore, sqlite.IdempotentApply, late)
	require.True(t, elsewhereFlag(t, own, both), "one of two answers is not confirmed")
}

// Test 8: a missing row means not confirmed; a lost or broken table on a
// writable store is an error, never "not confirmed". The read-only store
// without the table is TestDecisionProof_MissingTable in the store package.
func TestDecisionProof_MissingAndBroken(t *testing.T) {
	t.Run("row", func(t *testing.T) {
		b := newAnsweredBoard(t)
		proofExec(t, b.st, `DELETE FROM decision_local_proofs WHERE event_id = ?`, b.answer.EventID)
		require.True(t, elsewhereFlag(t, b.svc, b.id))
	})
	t.Run("table", func(t *testing.T) {
		b := newAnsweredBoard(t)
		proofExec(t, b.st, `DROP TABLE decision_local_proofs`)
		_, err := b.svc.Show(t.Context(), b.id, "founder")
		require.ErrorContains(t, err, "read local proof")
	})
	t.Run("broken", func(t *testing.T) {
		b := newAnsweredBoard(t)
		proofExec(t, b.st, `ALTER TABLE decision_local_proofs RENAME COLUMN request_sha256 TO gone`)
		_, err := b.svc.Show(t.Context(), b.id, "founder")
		require.ErrorContains(t, err, "read local proof")
	})
}

// Test 9: each digest alone empty, NULL, upper case or short is not own.
func TestDecisionProof_MalformedDigest_IsFlagged(t *testing.T) {
	for _, column := range []string{"decision_sha256", "request_sha256"} {
		for name, value := range map[string]string{"empty": "''", "null": "NULL", "upper": "upper(" + column + ")", "short": "substr(" + column + ",1,63)"} {
			t.Run(column+"/"+name, func(t *testing.T) {
				b := newAnsweredBoard(t)
				proofExec(t, b.st, "UPDATE decision_local_proofs SET "+column+" = "+value+" WHERE event_id = ?", b.answer.EventID)
				require.True(t, elsewhereFlag(t, b.svc, b.id))
			})
		}
	}
}

// Tests 10, 16 and 27.
func TestDecisionProof_Scope(t *testing.T) {
	b := newAnsweredBoard(t)
	t.Run("journal-decides-not-decision-events", func(t *testing.T) {
		proofExec(t, b.st, `UPDATE decision_events SET payload_sha256 = 'x' WHERE event_id = ?`, b.answer.EventID)
		require.False(t, elsewhereFlag(t, b.svc, b.id))
	})
	t.Run("other-viewer", func(t *testing.T) {
		l, err := b.svc.loadByID(t.Context(), b.id)
		require.NoError(t, err)
		require.True(t, l.yours(b.answer.EventID, "founder"))
		require.False(t, l.yours(b.answer.EventID, "someone-else"))
	})
	t.Run("fold-ignores-proofs", func(t *testing.T) {
		with, err := b.svc.Show(t.Context(), b.id, "founder")
		require.NoError(t, err)
		proofExec(t, b.st, `DELETE FROM decision_local_proofs`)
		without, err := b.svc.Show(t.Context(), b.id, "founder")
		require.NoError(t, err)
		require.Equal(t, with.Card, without.Card)
	})
	t.Run("other-written-as", func(t *testing.T) {
		c := newAnsweredBoard(t)
		proofExec(t, c.st, `UPDATE decision_local_writes SET written_as = 'other' WHERE event_id = ?`, c.answer.EventID)
		require.True(t, elsewhereFlag(t, c.svc, c.id))
	})
	t.Run("other-event-id", func(t *testing.T) {
		c := newAnsweredBoard(t)
		other := *c.answer
		other.EventID = c.answer.EventID[:len(c.answer.EventID)-1] + "0"
		if other.EventID == c.answer.EventID {
			other.EventID = c.answer.EventID[:len(c.answer.EventID)-1] + "1"
		}
		c.redeliver(t, "hub", &other)
		require.True(t, elsewhereFlag(t, c.svc, c.id))
	})
}

// storedCounts counts what an answer writes, table by table: event, local row,
// proof, inbox ack.
func storedCounts(t *testing.T, st *sqlite.Store) (counts string) {
	t.Helper()
	require.NoError(t, st.WriteDB().QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM sync_events)||'/'||
		(SELECT count(*) FROM decision_local_writes)||'/'||(SELECT count(*) FROM decision_local_proofs)||'/'||
		(SELECT count(*) FROM agent_inbox_ack)`).Scan(&counts))
	return counts
}

// reopenDecisions closes the store and opens its file again. The new board
// passes the integrity check.
func reopenDecisions(t *testing.T, st *sqlite.Store) *sqlite.Store {
	t.Helper()
	var path, check string
	require.NoError(t, st.WriteDB().QueryRowContext(t.Context(), `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path))
	require.NoError(t, st.Close())
	reopened, err := sqlite.New(path, slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	require.NoError(t, reopened.WriteDB().QueryRowContext(t.Context(), `PRAGMA integrity_check`).Scan(&check))
	require.Equal(t, "ok", check)
	return reopened
}

// Test 12: a fault after the local row leaves nothing behind, also in the
// reopened store.
func TestDecisionProof_FaultAtProof_StoresNothing(t *testing.T) {
	svc, st := realDecisionService(t, DecisionConfig{})
	id := raiseReal(t, svc, "k1", "Merge it?").EventID
	before := storedCounts(t, st)
	proofExec(t, st, `CREATE TRIGGER fail_proof BEFORE INSERT ON decision_local_proofs BEGIN SELECT RAISE(ABORT, 'injected proof failure'); END`)
	_, err := svc.Answer(t.Context(), AnswerRequest{Ref: id, Author: "founder", RequestKey: "a1", Answer: okAnswer("approve")})
	require.ErrorContains(t, err, "injected proof failure")
	require.Equal(t, before, storedCounts(t, st))
	require.Equal(t, before, storedCounts(t, reopenDecisions(t, st)))
}

// Test 21: the request changes between validation and the write. The write is
// refused, not redone against the new request: the digest is compared before
// the fence, which would otherwise repeat the whole answer. An answer that was
// confirmed on a shown card gets the same conflict.
func TestDecisionProof_RequestChangedBeforeWrite_IsRefused(t *testing.T) {
	for name, confirmed := range map[string]bool{"plain": false, "confirmed": true} {
		t.Run(name, func(t *testing.T) {
			svc, st := realDecisionService(t, DecisionConfig{})
			id := raiseReal(t, svc, "k1", "Merge it?").EventID
			r := AnswerRequest{Ref: id, Author: "founder", RequestKey: "a1", Answer: okAnswer("approve")}
			if confirmed {
				shown, err := svc.Show(t.Context(), id, "founder")
				require.NoError(t, err)
				r.Confirmed = &shown
			}
			before := storedCounts(t, st)
			svc.beforeWrite = func() {
				proofExec(t, st, `UPDATE sync_events SET payload = json_set(payload, '$.decision.question', 'Delete it?') WHERE event_id = ?`, id)
			}
			_, err := svc.Answer(t.Context(), r)
			wantCode(t, err, DecisionConflict)
			require.Equal(t, before, storedCounts(t, st), "no event, local row, proof or ack")
			view, err := svc.Show(t.Context(), id, "founder")
			require.NoError(t, err)
			require.Empty(t, view.Answers)
		})
	}
}

// Test 23: a retry of the same answer stores no second proof.
func TestDecisionProof_Retry_KeepsTheFirst(t *testing.T) {
	b := newAnsweredBoard(t)
	before := proofRows(t, b.st)
	require.Equal(t, b.answer.EventID, answerReal(t, b.svc, b.id))
	require.Equal(t, before, proofRows(t, b.st))
}

// Tests 14, 18 and 32: reindex keeps the values; a store from before the
// change gets the table at open and nothing is filled in.
func TestDecisionProof_UpgradeAndReindex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.db")
	st, err := sqlite.New(path, slog.Default())
	require.NoError(t, err)
	now := time.Now().UTC()
	require.NoError(t, st.CreateNode(t.Context(), &model.Node{ID: "MTIX-1", Project: "MTIX", Title: "t", Status: model.StatusOpen,
		NodeType: model.NodeTypeEpic, Priority: model.PriorityMedium, Weight: 1, CreatedAt: now, UpdatedAt: now, ContentHash: "h"}))
	cfg := DecisionConfig{Now: func() time.Time { return time.Now().UTC() }}
	svc, err := NewDecisionService(NewSQLiteDecisionStore(st), cfg)
	require.NoError(t, err)
	id := raiseReal(t, svc, "k1", "Merge it?").EventID
	answerReal(t, svc, id)

	before := proofRows(t, st)
	require.NoError(t, st.ReindexDecisions(t.Context()))
	require.Equal(t, before, proofRows(t, st))

	proofExec(t, st, `DROP TABLE decision_local_proofs`)
	require.NoError(t, st.Close())
	st, err = sqlite.New(path, slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	require.Empty(t, proofRows(t, st))
	svc, err = NewDecisionService(NewSQLiteDecisionStore(st), cfg)
	require.NoError(t, err)
	require.True(t, elsewhereFlag(t, svc, id))
}

// Tests 29 and 30: proofs travel with the database. A copy taken after an
// answer shows it as own; one taken before it does not.
func TestDecisionProof_CopiedAndOlderDatabase(t *testing.T) {
	b := newAnsweredBoard(t)
	older := filepath.Join(t.TempDir(), "older.db")
	later := raiseReal(t, b.svc, "k2", "Ship it?").EventID
	proofExec(t, b.st, `VACUUM INTO ?`, older)
	laterAnswer, _ := pushDecisions(t, b.st, answerReal(t, b.svc, later))

	st, err := sqlite.New(older, slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	svc, err := NewDecisionService(NewSQLiteDecisionStore(st), DecisionConfig{Now: func() time.Time { return time.Now().UTC() }})
	require.NoError(t, err)
	require.False(t, elsewhereFlag(t, svc, b.id), "answered before the copy")
	deliverDecisions(t, st, sqlite.IdempotentApply, laterAnswer)
	require.True(t, elsewhereFlag(t, svc, later), "answered after the copy")
}

// Test 25: a member this version does not know is part of the object. Kept it
// is the own answer, dropped or changed it is not.
func TestDecisionProof_UnknownMember(t *testing.T) {
	edits := map[string]func(_, decision map[string]any){
		"kept":    nil,
		"dropped": func(_, d map[string]any) { delete(d, "x_extra") },
		"changed": func(_, d map[string]any) { d["x_extra"] = "changed" },
	}
	for name, edit := range edits {
		t.Run(name, func(t *testing.T) {
			svc, st := realDecisionService(t, DecisionConfig{})
			id := raiseReal(t, svc, "k1", "Merge it?").EventID
			l, err := svc.loadByID(t.Context(), id)
			require.NoError(t, err)
			raw := []byte(`{"v":1,"kind":"answer","request_key":"x1","target":"` + id + `","option":"approve","note":"ok",` +
				`"channel":"cli-tty","decider":{"kind":"user"},"opened_links":[0],"x_extra":"kept"}`)
			res, err := svc.store.WriteDecision(t.Context(), DecisionWrite{Target: id, Author: "founder", To: "agent-a",
				RequestSHA256: l.req.PayloadSHA256,
				Build:         func(DecisionBuild) (DecisionBuilt, error) { return DecisionBuilt{Payload: raw, Body: "Answer"}, nil }})
			require.NoError(t, err)
			b := answeredBoard{svc: svc, st: st, id: id}
			b.answer, b.others = pushDecisions(t, st, res.EventID)
			back := b.answer
			if edit != nil {
				back = changedEvent(t, b.answer, edit)
			}
			b.redeliver(t, "hub", back)
			require.Equal(t, edit != nil, elsewhereFlag(t, svc, id))
		})
	}
}

// Test 26: the card flag says that one answer is not confirmed; whether the
// closing answer is yours is decided for the pinned answer alone.
func TestDecisionProof_PinnedAnswerIsJudgedAlone(t *testing.T) {
	for name, pinOwn := range map[string]bool{"own-pinned": true, "foreign-pinned": false} {
		t.Run(name, func(t *testing.T) {
			svc, st := realDecisionService(t, DecisionConfig{})
			require.NoError(t, st.CompleteDecisionCatchUp(t.Context(), false))
			id := raiseReal(t, svc, "k1", "Merge it?").EventID
			raised, err := st.ReadPendingEvents(t.Context(), 1000)
			require.NoError(t, err)
			other, otherStore := secondMachine(t, raised)
			res, err := other.Answer(t.Context(), AnswerRequest{Ref: id, Author: "founder", RequestKey: "from-elsewhere", Answer: okAnswer("approve")})
			require.NoError(t, err)
			foreign, _ := pushDecisions(t, otherStore, res.EventID)
			own := answerReal(t, svc, id)
			deliverDecisions(t, st, sqlite.IdempotentApply, foreign)
			pinned := foreign.EventID
			if pinOwn {
				pinned = own
			}
			_, err = svc.Outcome(t.Context(), OutcomeRequest{Ref: id, Author: "agent-a", RequestKey: "o1", Answer: pinned, Result: "applied"})
			require.NoError(t, err)
			flags := founderFlags(t, svc, id)
			require.True(t, flags.AnsweredAsYouElsewhere)
			require.Equal(t, !pinOwn, flags.ClosedWithoutYourAnswer)
		})
	}
}

// Test 28: a redacted answer raises neither flag, also when it came after a
// withdrawal. Unredacted, a confirmed answer raises the after-withdraw flag and
// an unconfirmed one the elsewhere flag; one answer cannot raise both.
func TestDecisionProof_RedactedAnswer_NoFlag(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	withdrawEvent(t, st, id)
	confirmed := seedAnswer(t, st, "founder", id, "approve", "")
	unconfirmed := seedAnswer(t, st, "founder", id, "approve", "unconfirmed")
	st.local = map[string]string{confirmed: "founder"}
	flags := flagsFor(t, svc, id, "founder")
	require.True(t, flags.AnsweredAsYouElsewhere, "control")
	require.True(t, flags.AnswerAfterWithdraw, "control")
	for i := range st.events {
		if e := st.events[i].ID; e == confirmed || e == unconfirmed {
			st.events[i].Redacted = true
		}
	}
	flags = flagsFor(t, svc, id, "founder")
	require.False(t, flags.AnsweredAsYouElsewhere)
	require.False(t, flags.AnswerAfterWithdraw)
}

// Test 28: an answer whose request this board does not hold makes no card and
// so no flag. When the request arrives the answer is judged like any other.
func TestDecisionProof_OrphanedAnswer_NoFlag(t *testing.T) {
	svc, st := realDecisionService(t, DecisionConfig{})
	id := raiseReal(t, svc, "k1", "Merge it?").EventID
	answerReal(t, svc, id)
	request, others := pushDecisions(t, st, id)

	other, otherStore := secondMachine(t, others)
	_, err := other.Show(t.Context(), id, "founder")
	wantCode(t, err, DecisionNotFound)
	page, err := other.List(t.Context(), "founder", DecisionFilter{Limit: 10})
	require.NoError(t, err)
	require.Empty(t, page.Views)

	deliverDecisions(t, otherStore, sqlite.IdempotentApply, request)
	require.True(t, elsewhereFlag(t, other, id))
}

// Test 33, disk full: a write that cannot allocate a page stores nothing, and
// the reopened board is consistent.
func TestDecisionProof_DiskFull_StoresNothing(t *testing.T) {
	svc, st := realDecisionService(t, DecisionConfig{})
	id := raiseReal(t, svc, "k1", "Merge it?").EventID
	before := storedCounts(t, st)
	proofExec(t, st, `VACUUM`)
	var pages int
	require.NoError(t, st.WriteDB().QueryRowContext(t.Context(), `PRAGMA page_count`).Scan(&pages))
	proofExec(t, st, fmt.Sprintf(`PRAGMA max_page_count = %d`, pages))
	answer := okAnswer("approve")
	answer.Note = strings.Repeat("n", 16000)
	r := AnswerRequest{Ref: id, Author: "founder", RequestKey: "a1", Answer: answer}
	_, err := svc.Answer(t.Context(), r)
	require.ErrorContains(t, err, "database or disk is full")

	// The page limit belongs to the closed connection. With room again the same
	// answer is stored, so the limit alone stopped it.
	st = reopenDecisions(t, st)
	require.Equal(t, before, storedCounts(t, st))
	svc, err = NewDecisionService(NewSQLiteDecisionStore(st), DecisionConfig{Now: func() time.Time { return time.Now().UTC() }})
	require.NoError(t, err)
	_, err = svc.Answer(t.Context(), r)
	require.NoError(t, err)
	require.NotEqual(t, before, storedCounts(t, st))
}

// Test 24: every kind of decision written here gets a proof, and only an
// answer names a request. The other proofs change no flag.
func TestDecisionProof_OtherKinds_HaveNoRequestDigest(t *testing.T) {
	b := newAnsweredBoard(t)
	_, err := b.svc.Outcome(t.Context(), OutcomeRequest{Ref: b.id, Author: "agent-a", RequestKey: "o1", Answer: b.answer.EventID, Result: "applied"})
	require.NoError(t, err)
	second := raiseReal(t, b.svc, "k2", "Ship it?").EventID
	_, err = b.svc.Withdraw(t.Context(), WithdrawRequest{Ref: second, Author: "agent-a", RequestKey: "w1", Withdraw: model.DecisionWithdraw{ReasonCode: "moot"}})
	require.NoError(t, err)

	rows, err := b.st.WriteDB().QueryContext(t.Context(), `SELECT e.kind, count(*), count(p.decision_sha256), count(p.request_sha256)
		FROM decision_events e LEFT JOIN decision_local_proofs p USING (event_id) GROUP BY e.kind`)
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	got := map[string][3]int{}
	for rows.Next() {
		var kind string
		var n [3]int
		require.NoError(t, rows.Scan(&kind, &n[0], &n[1], &n[2]))
		got[kind] = n
	}
	require.NoError(t, rows.Err())
	require.Equal(t, map[string][3]int{"request": {2, 2, 0}, "answer": {1, 1, 1}, "outcome": {1, 1, 0}, "withdraw": {1, 1, 0}}, got)

	first, other := founderFlags(t, b.svc, b.id), flagsFor(t, b.svc, second, "founder")
	proofExec(t, b.st, `DELETE FROM decision_local_proofs WHERE request_sha256 IS NULL`)
	require.Equal(t, first, founderFlags(t, b.svc, b.id))
	require.Equal(t, other, flagsFor(t, b.svc, second, "founder"))
}

// Test 20: neither a private export nor the events that a push sends hold the
// proof table or one of its values. The relay files are checked with the real
// binary in TestReleased054_DecisionBoard_OpenApplyReconcileThenForcedRebuild.
func TestDecisionProof_ExportAndPushedEvents_HoldNoProof(t *testing.T) {
	b := newAnsweredBoard(t)
	data, err := b.st.ExportWithInbox(t.Context(), "", "")
	require.NoError(t, err)
	export, err := json.Marshal(data)
	require.NoError(t, err)
	pushed, err := json.Marshal(append([]*model.SyncEvent{b.answer}, b.others...))
	require.NoError(t, err)
	var decision, request string
	require.NoError(t, b.st.WriteDB().QueryRowContext(t.Context(), `SELECT decision_sha256, request_sha256 FROM decision_local_proofs
		WHERE event_id = ?`, b.answer.EventID).Scan(&decision, &request))
	for name, sent := range map[string]string{"export": string(export), "push": string(pushed)} {
		require.Contains(t, sent, b.answer.EventID, name+" holds the answer")
		for _, private := range []string{"decision_local_proofs", "decision_sha256", "request_sha256", decision, request} {
			require.NotContains(t, sent, private, name)
		}
	}
}

// Tests 15 and 25: the clocks of the envelope and the order of the members are
// not part of the decision object.
func TestDecisionProof_OtherClockOrOrder_IsOwn(t *testing.T) {
	b := newAnsweredBoard(t)
	clocks := *b.answer
	clocks.WallClockTS += 5000
	clocks.CreatedAt = clocks.CreatedAt.Add(5 * time.Second)
	ordered := *b.answer
	ordered.Payload = reversedDecision(t, b.answer.Payload)
	require.JSONEq(t, string(b.answer.Payload), string(ordered.Payload))
	require.NotEqual(t, string(b.answer.Payload), string(ordered.Payload))
	for name, back := range map[string]*model.SyncEvent{"clocks": &clocks, "order": &ordered} {
		b.redeliver(t, "hub", back)
		require.False(t, elsewhereFlag(t, b.svc, b.id), name)
	}
}

// reversedDecision writes the members of the decision object in reverse
// alphabetical order.
func reversedDecision(t *testing.T, payload json.RawMessage) json.RawMessage {
	t.Helper()
	var outer, inner map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(payload, &outer))
	require.NoError(t, json.Unmarshal(outer["decision"], &inner))
	members := make([]string, 0, len(inner))
	for name, value := range inner {
		members = append(members, fmt.Sprintf("%q:%s", name, value))
	}
	slices.Sort(members)
	slices.Reverse(members)
	outer["decision"] = json.RawMessage("{" + strings.Join(members, ",") + "}")
	raw, err := json.Marshal(outer)
	require.NoError(t, err)
	return raw
}
