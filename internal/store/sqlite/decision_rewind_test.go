// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"database/sql"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
)

// rewindProofSQL renders every proof row.
const rewindProofSQL = `SELECT COALESCE(group_concat(event_id||'|'||decision_sha256||'|'||request_sha256, ';'), '') FROM decision_local_proofs`

// rewindWritesSQL renders every local row with its exact values.
const rewindWritesSQL = `SELECT COALESCE(group_concat(r, ';'), '') FROM
	(SELECT event_id||'|'||written_as||'|'||written_at AS r FROM decision_local_writes ORDER BY event_id)`

const (
	rewindRequest = "00000000-04d2-7000-8000-000000000001"
	rewindReply   = "00000000-04d2-7000-8000-000000000002"
	rewindTail    = "00000000-04d2-7000-8000-000000000003"
	rewindAnswer  = `{"to":"reader","body":"Yes","decision":{"v":1,"kind":"answer","request_key":"reply","target":"` + rewindRequest + `","note":"Yes","channel":"cli-tty","decider":{"kind":"user"}}}`
)

func emitRewind(t *testing.T, s *Store, id, node string, op model.OpType, body string) {
	t.Helper()
	require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
		return emitEvent(t.Context(), tx, emitParams{EventID: id, NodeID: node, OpType: op, Payload: json.RawMessage(body), Author: "reader"})
	}))
}

func rewindScalar[T int | string](t *testing.T, db *sql.DB, query string, args ...any) T {
	t.Helper()
	var v T
	require.NoError(t, db.QueryRowContext(t.Context(), query, args...).Scan(&v))
	return v
}

func rewindExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), query, args...)
	require.NoError(t, err)
}

func TestDecisionRewindDiscard(t *testing.T) {
	for _, mode := range []string{"success", "rollback"} {
		t.Run(mode, func(t *testing.T) {
			s, db, dir := reconcileTestStore(t)
			seedRecoveryMachineHash(t, s)
			emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
			// An already absent event's stamp belongs to an earlier import drop.
			rewindExec(t, db, "INSERT INTO decision_local_writes SELECT ?,written_as,written_at FROM decision_local_writes", "absent")
			rewindExec(t, db, "INSERT INTO decision_acks VALUES(?,?,?,?)", rewindRequest, "reader", "closed", "before")
			rewindExec(t, db, "INSERT INTO decision_local_proofs VALUES(?,?,?)", rewindRequest, "d1", "r1")
			proof := func() string { return rewindScalar[string](t, db, rewindProofSQL) }
			want := rewindRequest + "|d1|r1"
			require.Equal(t, want, proof())
			writes := rewindScalar[string](t, db, rewindWritesSQL)
			defer func() {
				// Test 13: the reopened store holds the exact old values.
				require.NoError(t, s.Close())
				reopened, err := New(s.dbPath, slog.Default())
				require.NoError(t, err)
				defer func() { require.NoError(t, reopened.Close()) }()
				require.Equal(t, want, rewindScalar[string](t, reopened.WriteDB(), rewindProofSQL))
				require.Equal(t, writes, rewindScalar[string](t, reopened.WriteDB(), rewindWritesSQL))
			}()
			if mode == "rollback" {
				rewindExec(t, db, "CREATE TRIGGER refuse_clear BEFORE DELETE ON decision_index BEGIN SELECT RAISE(ABORT,'clear refused'); END")
				require.ErrorContains(t, DiscardLocal(t.Context(), s, dir), "clear refused")
				require.Equal(t, 1, rewindScalar[int](t, db, "SELECT count(*) FROM sync_events"))
				require.Equal(t, 2, rewindScalar[int](t, db, "SELECT count(*) FROM decision_local_writes"))
				return
			}
			for range 2 {
				require.NoError(t, DiscardLocal(t.Context(), s, dir))
			}
			require.Zero(t, rewindScalar[int](t, db, "SELECT (SELECT count(*) FROM decision_index)+(SELECT count(*) FROM decision_events)+(SELECT count(*) FROM decision_ticket_refs)+watermark_rowid FROM decision_index_meta"))
			require.Equal(t, 2, rewindScalar[int](t, db, "SELECT count(*) FROM decision_local_writes"), "a discard keeps the local records")
			require.Equal(t, 1, rewindScalar[int](t, db, "SELECT count(*) FROM decision_first_seen JOIN decision_acks ON decision_id=event_id CROSS JOIN decision_local_meta WHERE baseline_at IS NOT NULL"))
		})
	}
}

func TestDecisionRewindImportDrop(t *testing.T) {
	for _, mode := range []string{"replace", "older writer"} {
		t.Run(mode, func(t *testing.T) {
			s, db, _ := reconcileTestStore(t)
			seedRecoveryMachineHash(t, s)
			seedTree(t, s)
			emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
			// The request belongs to reader and names human as its recipient.
			// The pending free-text answer must be eligible before the drop.
			require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
				return emitEvent(t.Context(), tx, emitParams{EventID: rewindReply, NodeID: "MTIX-2", Author: "human", OpType: model.OpComment, Payload: json.RawMessage(rewindAnswer)})
			}))
			emitRewind(t, s, rewindTail, "MTIX-1", model.OpComment, "{}")
			// Test 14: a replace import, a repair, a reindex and a reopen leave
			// the proofs and the local rows as they are.
			rewindExec(t, db, "INSERT INTO decision_local_proofs VALUES(?,?,?)", rewindReply, "d2", "r2")
			writes := rewindScalar[string](t, db, rewindWritesSQL)
			defer func() {
				require.NoError(t, s.ReindexDecisions(t.Context()))
				require.NoError(t, s.Close())
				reopened, err := New(s.dbPath, slog.Default())
				require.NoError(t, err)
				defer func() { require.NoError(t, reopened.Close()) }()
				require.Equal(t, rewindReply+"|d2|r2", rewindScalar[string](t, reopened.WriteDB(), rewindProofSQL))
				require.Equal(t, writes, rewindScalar[string](t, reopened.WriteDB(), rewindWritesSQL))
			}()
			if mode == "older writer" {
				// Execute the actual old import predicate with no projection maintenance.
				rewindExec(t, db, deleteEventsOfDropped, "MTIX-2", "[]")
				require.Equal(t, 1, rewindScalar[int](t, db, "SELECT count(*) FROM decision_index_meta m JOIN sync_events e ON e.rowid=m.watermark_rowid AND e.event_id=m.watermark_event_id"))
				require.Equal(t, rewindReply, rewindScalar[string](t, db, "SELECT event_id FROM decision_events d WHERE NOT EXISTS(SELECT 1 FROM sync_events e WHERE e.event_id=d.event_id)"))
				// Status repair must validate even when the node itself needs no correction.
				_, _, err := s.RepairNodeStatus(t.Context(), "MTIX-1", "reader", false)
				require.NoError(t, err)
			} else {
				data, err := s.Export(t.Context(), "", "")
				require.NoError(t, err)
				for i, n := range data.Nodes {
					if n.ID == "MTIX-2" {
						data.Nodes = append(data.Nodes[:i], data.Nodes[i+1:]...)
						break
					}
				}
				data.NodeCount = len(data.Nodes)
				require.NoError(t, RecomputeExportChecksum(data))
				_, err = s.Import(t.Context(), data, ImportModeReplace, true)
				require.NoError(t, err)
			}
			require.Equal(t, rewindRequest, rewindScalar[string](t, db, "SELECT event_id FROM decision_events"))
			require.Equal(t, 1, rewindScalar[int](t, db, "SELECT count(*) FROM decision_events"))
			require.Equal(t, rewindTail, rewindScalar[string](t, db, "SELECT watermark_event_id FROM decision_index_meta"))
			require.Equal(t, 2, rewindScalar[int](t, db, "SELECT count(*) FROM decision_local_writes"))
		})
	}
}

func TestDecisionRewindRestore(t *testing.T) {
	src, sourceDB := emitTestStore(t)
	seedRecoveryMachineHash(t, src)
	seedTree(t, src)
	body := strings.Replace(decisionComment, `"v":1`, `"ignored":null,"v":1`, 1)
	emitRewind(t, src, rewindRequest, "MTIX-1", model.OpComment, body)
	data, err := src.ExportWithInbox(t.Context(), "", "")
	require.NoError(t, err)
	s, db := emitTestStore(t)
	for range 2 {
		_, err := s.Import(t.Context(), data, ImportModeMerge, true)
		require.NoError(t, err)
		require.Equal(t, rewindRequest, rewindScalar[string](t, db, "SELECT decision_id FROM decision_index"))
		require.Zero(t, rewindScalar[int](t, db, "SELECT count(*) FROM decision_local_writes"))
	}
	// The legacy equality check drops the first duplicate, hiding an invalid surrogate from A1.
	event := makeApplyEvent(t, model.OpComment, "MTIX-1", "reader", 1, json.RawMessage(strings.Replace(decisionComment, `"v":1`, `"ignored":"\ud800","ignored":null,"v":1`, 1)))
	event.EventID = rewindRequest
	require.ErrorIs(t, applyOnce(t, s, event), model.ErrConflict)
	require.Equal(t, 1, rewindScalar[int](t, db, "SELECT count(*) FROM inbox_restored_events"))
	// Equivalent bytes under A1 ingest can acquire the real clocks without replaying mail.
	event.Payload = json.RawMessage(strings.Replace(body, `"v":1`, `"v":2,"v":1`, 1))
	event.UID = rewindScalar[string](t, sourceDB, "SELECT uid FROM sync_events WHERE event_id=?", rewindRequest)
	for range 2 {
		require.NoError(t, applyOnce(t, s, event))
	}
	require.Equal(t, body, rewindScalar[string](t, db, "SELECT payload FROM sync_events WHERE event_id=?", rewindRequest))
	require.Zero(t, rewindScalar[int](t, db, "SELECT count(*) FROM inbox_restored_events"))
	require.Equal(t, rewindScalar[string](t, sourceDB, "SELECT payload_sha256 FROM decision_events"), rewindScalar[string](t, db, "SELECT payload_sha256 FROM decision_events"))
}

func TestDecisionRewindWorkflowRepair(t *testing.T) {
	s, db, _ := reconcileTestStore(t)
	seedRecoveryMachineHash(t, s)
	seedTree(t, s)
	require.NoError(t, s.TransitionStatus(t.Context(), "MTIX-2", model.StatusInProgress, "working", "reader"))
	emitRewind(t, s, rewindRequest, "MTIX-2", model.OpComment, decisionComment)
	rewindExec(t, db, "UPDATE nodes SET status='open' WHERE id=?", "MTIX-2")
	_, applied, err := s.RepairNodeStatus(t.Context(), "MTIX-2", "reader", true)
	require.NoError(t, err)
	require.True(t, applied)
	require.Equal(t, 1, rewindScalar[int](t, db, "SELECT count(*) FROM decision_events WHERE event_id=?", rewindRequest))
	require.Equal(t, 1, rewindScalar[int](t, db, "SELECT count(*) FROM decision_index_meta m JOIN sync_events e ON e.rowid=m.watermark_rowid AND e.event_id=m.watermark_event_id WHERE e.op_type='transition_status' AND e.rowid=(SELECT max(rowid) FROM sync_events)"))
}

func TestDecisionRewindRestoreAtomic(t *testing.T) {
	src, _ := emitTestStore(t)
	seedRecoveryMachineHash(t, src)
	emitRewind(t, src, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	data, err := src.ExportWithInbox(t.Context(), "", "")
	require.NoError(t, err)
	s, db := emitTestStore(t)
	rewindExec(t, db, "CREATE TRIGGER refuse_card BEFORE INSERT ON decision_index BEGIN SELECT RAISE(ABORT,'card refused'); END")
	_, err = s.Import(t.Context(), data, ImportModeMerge, true)
	require.ErrorContains(t, err, "card refused")
	require.Zero(t, rewindScalar[int](t, db, "SELECT (SELECT count(*) FROM sync_events)+(SELECT count(*) FROM inbox_restored_events)+(SELECT count(*) FROM decision_events)"))
}

func TestDecisionRewindRestoreWireIdentity(t *testing.T) {
	// Ordinary JSON maps collapse both spellings to the replacement character.
	good := inboxJournalEvent{EventID: rewindRequest, Author: "reader", Payload: decisionComment}
	good.Payload = strings.Replace(good.Payload, `"question":"Proceed?"`, `"question":"Ship �?"`, 1)
	other := good
	other.Payload = strings.Replace(good.Payload, "�", `\ud800`, 1)
	require.False(t, sameInboxContent(good, other))
	require.False(t, sameInboxContent(other, good))
	other.Payload = strings.Replace(good.Payload, `"v":1`, `"v":2,"v":1`, 1)
	// A1 ingest uses the last duplicate value, in contrast to authoring.
	require.True(t, sameInboxContent(good, other))
}
