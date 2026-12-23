// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
)

const decisionComment = `{"to":"human","body":"Proceed?","decision":{"v":1,"kind":"request","request_key":"echo","question":"Proceed?","ticket":{"uid":"u","ancestors":["p"],"paths":["MTIX-1.1","MTIX-1"],"path_match":[true,true],"truncated":false}}}`

func TestDecisionProjection_EmptyOpen_DefersLocalScan(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	for _, name := range []string{"decision_events", "decision_index", "decision_local_writes", "decision_index_meta", "decision_local_meta", "decision_first_seen", "decision_acks", "decision_ticket_refs"} {
		var count int
		// Inspect the catalog independently of implementation names for indexes.
		require.NoError(t, db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", name).Scan(&count))
		require.Equal(t, 1, count, name)
	}
	var before, after sql.NullString
	// Read the one local baseline before and after the first journal write.
	const baseline = "SELECT baseline_at FROM decision_local_meta WHERE id=1"
	require.NoError(t, db.QueryRow(baseline).Scan(&before))
	require.False(t, before.Valid)
	for i := 0; i < 2; i++ {
		require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
			return emitEvent(t.Context(), tx, emitParams{NodeID: "MTIX-1", OpType: model.OpComment, Author: "asker", Payload: json.RawMessage(decisionComment)})
		}))
		require.NoError(t, db.QueryRow(baseline).Scan(&after))
		require.True(t, after.Valid)
		if i == 1 {
			require.Equal(t, before, after)
		}
		before = after
	}
	var events, hashes, writes, refs int
	// Echoes retain both event ids, the same digest, and independent immutable refs.
	require.NoError(t, db.QueryRow(`SELECT count(*),count(DISTINCT payload_sha256),(SELECT count(*) FROM decision_local_writes),(SELECT count(*) FROM decision_ticket_refs) FROM decision_events WHERE request_key=?`, "echo").Scan(&events, &hashes, &writes, &refs))
	require.Equal(t, []int{2, 1, 2, 4}, []int{events, hashes, writes, refs})
}

func TestDecisionProjection_Apply_RollsBackWithJournal(t *testing.T) {
	s, db := applyTestStore(t)
	create := makeApplyEvent(t, model.OpCreateNode, "MTIX-1", "peer", 1, &model.CreateNodePayload{Title: "x"})
	require.NoError(t, applyOnce(t, s, create))
	event := makeApplyEvent(t, model.OpComment, "MTIX-1", "peer", 2, json.RawMessage(decisionComment))
	rollback := errors.New("rollback after indexing")
	err := s.WithTx(t.Context(), func(tx *sql.Tx) error {
		if err := s.IdempotentApply(t.Context(), tx, event); err != nil {
			return err
		}
		var id string
		// The projection must already exist in the apply transaction.
		if err := tx.QueryRow("SELECT decision_id FROM decision_events WHERE event_id=?", event.EventID).Scan(&id); err != nil {
			return err
		}
		require.Equal(t, event.EventID, id)
		return rollback
	})
	require.ErrorIs(t, err, rollback)
	require.NoError(t, applyOnce(t, s, event))
	require.NoError(t, applyOnce(t, s, event))
	var seen, local int
	var baseline sql.NullString
	// Replay is idempotent and can never claim a local write or complete catch-up.
	require.NoError(t, db.QueryRow(`SELECT (SELECT count(*) FROM decision_first_seen),(SELECT count(*) FROM decision_local_writes), baseline_at FROM decision_local_meta`).Scan(&seen, &local, &baseline))
	require.Equal(t, 1, seen)
	require.Zero(t, local)
	require.False(t, baseline.Valid)
}

func TestDecisionProjection_JournalIdentity_DetectsReplacement(t *testing.T) {
	for _, damage := range []string{"watermark", "below watermark", "version", "gap"} {
		t.Run(damage, func(t *testing.T) {
			s, db := emitTestStore(t)
			seedRecoveryMachineHash(t, s)
			write := func(op model.OpType, payload string) {
				require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
					return emitEvent(t.Context(), tx, emitParams{NodeID: "MTIX-1", OpType: op, Author: "asker", Payload: json.RawMessage(payload)})
				}))
			}
			write(model.OpComment, decisionComment)
			write(model.OpDelete, "{}")
			var query string
			var args []any
			switch damage {
			case "watermark": // Replace only the witness event identity at its original rowid.
				query = "UPDATE sync_events SET event_id=? WHERE op_type=?"
				args = []any{"replacement", model.OpDelete}
			case "below watermark": // Leave the witness intact while removing an indexed event.
				query = "DELETE FROM sync_events WHERE op_type=?"
				args = []any{model.OpComment}
			case "version": // An obsolete projector needs to restore its derived rows.
				query = "DELETE FROM decision_events; UPDATE decision_index_meta SET projector_version=0"
			case "gap": // Simulate a legacy append beyond the scan position.
				query = `INSERT INTO sync_events(event_id,project_prefix,node_id,op_type,payload,wall_clock_ts,lamport_clock,vector_clock,author_id,author_machine_hash,sync_status,created_at)
 SELECT ?,project_prefix,node_id,op_type,payload,wall_clock_ts,lamport_clock,vector_clock,author_id,author_machine_hash,sync_status,created_at FROM sync_events WHERE op_type=?`
				args = []any{"gap", model.OpComment}
			}
			_, err := db.Exec(query, args...)
			require.NoError(t, err)
			require.NoError(t, s.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
			var diff, tail, seen int
			// Compare the projected set and scan witness with the current journal.
			require.NoError(t, db.QueryRow(`SELECT (SELECT count(*) FROM decision_events)-(SELECT count(*) FROM sync_events WHERE op_type='comment'),
 (SELECT count(*) FROM decision_index_meta m JOIN sync_events e ON e.rowid=m.watermark_rowid AND e.event_id=m.watermark_event_id WHERE e.rowid=(SELECT max(rowid) FROM sync_events)),
 (SELECT count(*) FROM decision_first_seen)`).Scan(&diff, &tail, &seen))
			require.Zero(t, diff)
			require.Equal(t, 1, tail)
			if damage == "watermark" || damage == "gap" {
				require.Equal(t, 3, seen)
			} else {
				require.Equal(t, 2, seen)
			}
		})
	}
}

func TestDecisionProjection_RaisedAt_UsesEventTime(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	// Seed the journal using retained ids as an older writer would.
	for _, id := range []string{"00000000-04d2-7000-8000-000000000000", "00000000-04d2-4000-8000-000000000000"} {
		require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
			return emitEvent(t.Context(), tx, emitParams{NodeID: "MTIX-1", Author: "asker", OpType: model.OpComment, Payload: json.RawMessage(decisionComment), EventID: id})
		}))
	}
	check := func() {
		t.Helper()
		// A dated request precedes one of unknown age.
		rows, err := db.Query("SELECT raised_at FROM decision_index ORDER BY state,raised_at DESC")
		require.NoError(t, err)
		defer rows.Close()
		var v sql.NullString
		require.True(t, rows.Next())
		require.NoError(t, rows.Scan(&v))
		require.Equal(t, "1970-01-01T00:00:01.234Z", v.String)
		require.True(t, rows.Next())
		require.NoError(t, rows.Scan(&v))
		require.False(t, v.Valid)
		require.NoError(t, rows.Err())
	}
	check()
	// A restored row acquires its actual timeline clock under the same id.
	_, err := db.Exec("UPDATE sync_events SET wall_clock_ts=?", 999999)
	require.NoError(t, err)
	require.NoError(t, s.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
	check()
	api, ok := any(s).(interface{ ReindexDecisions(context.Context) error })
	require.True(t, ok)
	require.NoError(t, api.ReindexDecisions(t.Context()))
	check()
}

func TestDecisionProjection_EnvelopeIdentity_UsesAuthor(t *testing.T) {
	for _, remote := range []bool{true, false} {
		s, db := applyTestStore(t)
		seedRecoveryMachineHash(t, s)
		require.NoError(t, applyOnce(t, s, makeApplyEvent(t, model.OpCreateNode, "MTIX-1", "peer", 1, &model.CreateNodePayload{Title: "node"})))
		for _, display := range []string{"", "legacy"} {
			payload := strings.Replace(decisionComment, `"question"`, `"answerers":["legacy"],"question"`, 1)
			if display != "" {
				payload = strings.Replace(payload, `"body"`, `"author_id":"legacy","body"`, 1)
			}
			event := makeApplyEvent(t, model.OpComment, "MTIX-1", "peer", 2, json.RawMessage(payload))
			if remote {
				require.NoError(t, applyOnce(t, s, event))
			} else {
				require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
					return emitEvent(t.Context(), tx, emitParams{EventID: event.EventID, NodeID: event.NodeID, Author: event.AuthorID, OpType: event.OpType, Payload: event.Payload})
				}))
			}
		}
		for pass := 0; pass < 2; pass++ {
			var authors, writes int
			// Both display-author variants must validate and group under the envelope.
			require.NoError(t, db.QueryRow(`SELECT count(*),(SELECT count(*) FROM decision_local_writes WHERE written_as=?) FROM decision_events e JOIN decision_index i ON i.decision_id=e.event_id WHERE e.author=? AND i.asker=? AND i.state='open'`, "peer", "peer", "peer").Scan(&authors, &writes))
			require.Equal(t, 2, authors)
			if remote {
				require.Zero(t, writes)
			} else {
				require.Equal(t, 2, writes)
			}
			api, ok := any(s).(interface{ ReindexDecisions(context.Context) error })
			require.True(t, ok)
			require.NoError(t, api.ReindexDecisions(t.Context()))
		}
	}
}

func TestDecisionProjection_MalformedAndUnsupportedRequests_Retained(t *testing.T) {
	s, db := applyTestStore(t)
	require.NoError(t, applyOnce(t, s, makeApplyEvent(t, model.OpCreateNode, "MTIX-1", "peer", 1, &model.CreateNodePayload{Title: "x"})))
	for _, tc := range []struct{ change, reason string }{
		{`"v":2`, "unsupported"},
		{`"v":1,"extension":1e9999`, "malformed"},
		{`"v":1,"answerers":["peer"]`, "malformed"},
	} {
		payload := strings.Replace(decisionComment, `"v":1`, tc.change, 1)
		event := makeApplyEvent(t, model.OpComment, "MTIX-1", "peer", 2, json.RawMessage(payload))
		require.NoError(t, applyOnce(t, s, event))
		var state, reason string
		// Invalid requests remain visible, and cannot gain authority.
		require.NoError(t, db.QueryRow("SELECT state,invalid_reason FROM decision_index WHERE decision_id=?", event.EventID).Scan(&state, &reason))
		require.Equal(t, "invalid", state)
		require.Equal(t, tc.reason, reason)
	}
}

func TestDecisionProjection_SameKeyDifferentPayloads_Survive(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	for _, comment := range []string{decisionComment, strings.Replace(decisionComment, `"kind":"request"`, `"extension":true,"kind":"request"`, 1)} {
		require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
			return emitEvent(t.Context(), tx, emitParams{NodeID: "MTIX-1", Author: "asker", OpType: model.OpComment, Payload: json.RawMessage(comment)})
		}))
	}
	var count, digests int
	// Extensions participate in the canonical digest even when the author reuses a key.
	require.NoError(t, db.QueryRow("SELECT count(*),count(DISTINCT payload_sha256) FROM decision_events WHERE author=? AND request_key=?", "asker", "echo").Scan(&count, &digests))
	require.Equal(t, []int{2, 2}, []int{count, digests})
}

func TestDecisionProjection_ExtendedUUIDv7Time_HandlesTimeRange(t *testing.T) {
	// Even the last representable UUIDv7 millisecond belongs to the asker.
	require.Equal(t, "10889-08-02T05:31:50.655Z", decisionRaisedAt("ffffffff-ffff-7000-8000-000000000000"))
}
