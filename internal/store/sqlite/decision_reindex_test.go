// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
)

func TestDecisionProjection_OrphanJoin_PreservesSnapshotDuringRebuild(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	const request = "00000000-04d2-7000-8000-000000000000"
	const reply = "00000000-04d3-7000-8000-000000000000"
	emit := func(id, payload string) {
		require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
			return emitEvent(t.Context(), tx, emitParams{EventID: id, NodeID: "MTIX-1", Author: "agent", OpType: model.OpComment, Payload: json.RawMessage(payload)})
		}))
	}
	emit(reply, `{"decision":{"kind":"withdraw","v":1,"request_key":"reply","target":"`+request+`"}}`)
	var target string
	// A reply arriving first is kept under the absent request's id.
	require.NoError(t, db.QueryRow("SELECT decision_id FROM decision_events WHERE event_id=?", reply).Scan(&target))
	require.Equal(t, request, target)
	emit(request, decisionComment)
	// Change both mutable journal identifiers without touching its witness.
	_, err := db.Exec("UPDATE sync_events SET node_id=?,uid=? WHERE event_id=?", "RENAMED-8", "carried", request)
	require.NoError(t, err)
	// A replica-local acknowledgement must survive repair.
	_, err = db.Exec("INSERT INTO decision_acks VALUES(?,?,?,?)", request, "reader", "closed", "2026-01-01")
	require.NoError(t, err)
	check := func(rebuilding bool) {
		uid, path, flag, err := s.DecisionTicket(t.Context(), request)
		require.NoError(t, err)
		require.Equal(t, "carried", uid)
		require.Equal(t, "RENAMED-8", path)
		require.Equal(t, rebuilding, flag)
	}
	check(false)
	before := decisionFactTimes(t, db, request)
	fail := errors.New("roll back reindex")
	err = s.withLocalTx(t.Context(), func(tx *sql.Tx) error {
		if err := s.rebuildDecisions(t.Context(), tx); err != nil {
			return err
		}
		check(true)
		return fail
	})
	require.ErrorIs(t, err, fail)
	check(false)
	require.NoError(t, s.ReindexDecisions(t.Context()))
	check(false)
	require.Equal(t, before, decisionFactTimes(t, db, request))
	var acks, writes, seen int
	// Rebuild leaves all replica facts intact.
	require.NoError(t, db.QueryRow("SELECT (SELECT count(*) FROM decision_acks),(SELECT count(*) FROM decision_local_writes),(SELECT count(*) FROM decision_first_seen)").Scan(&acks, &writes, &seen))
	require.Equal(t, []int{1, 2, 2}, []int{acks, writes, seen})
}

func TestDecisionBaseline_Unset_SuppressesClosures(t *testing.T) {
	s, db := applyTestStore(t)
	create := makeApplyEvent(t, model.OpCreateNode, "MTIX-1", "peer", 1, &model.CreateNodePayload{Title: "node"})
	require.NoError(t, applyOnce(t, s, create))
	change := makeApplyEvent(t, model.OpComment, "MTIX-1", "peer", 2, json.RawMessage(decisionComment))
	require.NoError(t, applyOnce(t, s, change))
	api, ok := any(s).(interface {
		DecisionSeenAfterBaseline(context.Context, string) (bool, error)
	})
	require.True(t, ok)
	check := func(want bool) {
		got, err := api.DecisionSeenAfterBaseline(t.Context(), change.EventID)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	check(false)
	for _, item := range []struct {
		sql  string
		want bool
	}{
		{"UPDATE decision_local_meta SET baseline_at=(SELECT seen_at FROM decision_first_seen WHERE event_id=?)", false},
		{"UPDATE decision_local_meta SET baseline_at=? ", true},
	} {
		arg := change.EventID
		if item.want {
			arg = "1970-01-01T00:00:00.000000000Z"
		}
		// Exercise strict equality and post-baseline arrival independently of wall time.
		_, err := db.Exec(item.sql, arg)
		require.NoError(t, err)
		check(item.want)
	}
}

func TestDecisionProjection_LegacyGap_FirstWriteRepairsIndex(t *testing.T) {
	for _, mode := range []string{"write", "reindex"} {
		t.Run(mode, func(t *testing.T) {
			s, db := emitTestStore(t)
			seedRecoveryMachineHash(t, s)
			require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
				return emitEvent(t.Context(), tx, emitParams{NodeID: "MTIX-1", Author: "asker", OpType: model.OpComment, Payload: json.RawMessage(decisionComment)})
			}))
			original := readOneEvent(t, db).EventID
			reopened, err := New(s.dbPath, s.logger)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, reopened.Close()) })
			// A legacy writer replaces the sole journal row under the same rowid.
			_, err = db.Exec("UPDATE sync_events SET event_id=?", "legacy-request")
			require.NoError(t, err)
			var id string
			// Other connections keep the previous snapshot until repair commits.
			require.NoError(t, db.QueryRow("SELECT event_id FROM decision_events").Scan(&id))
			require.Equal(t, original, id)
			if mode == "reindex" {
				require.NoError(t, reopened.ReindexDecisions(t.Context()))
			} else {
				require.NoError(t, reopened.WithTx(t.Context(), func(tx *sql.Tx) error {
					_, err := tx.Exec("INSERT INTO meta(key,value) VALUES('first-write','yes')")
					return err
				}))
			}
			// Both repair entry points publish the new identity.
			require.NoError(t, db.QueryRow("SELECT event_id FROM decision_events").Scan(&id))
			require.Equal(t, "legacy-request", id)
			var version int
			// The additive projector uses its own version independently of the board schema.
			require.NoError(t, db.QueryRow("SELECT value FROM meta WHERE key=?", "schema_version").Scan(&version))
			require.Equal(t, 4, version, "A2 is additive on the released v4 board schema")
		})
	}
}

func TestDecisionProjection_LocalProjectionFailure_RollsBackJournal(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	// Abort late, after the journal event and derived card were both inserted.
	_, err := db.Exec("CREATE TRIGGER deny_local_fact BEFORE INSERT ON decision_local_writes BEGIN SELECT RAISE(ABORT,'local fact refused'); END")
	require.NoError(t, err)
	err = s.WithTx(t.Context(), func(tx *sql.Tx) error {
		return emitEvent(t.Context(), tx, emitParams{NodeID: "MTIX-1", Author: "asker", OpType: model.OpComment, Payload: json.RawMessage(decisionComment)})
	})
	require.ErrorContains(t, err, "local fact refused")
	var events, cards, watermark int
	// No partial card, local mutation or scan position can commit on failure.
	require.NoError(t, db.QueryRow("SELECT (SELECT count(*) FROM sync_events),(SELECT count(*) FROM decision_index),watermark_rowid FROM decision_index_meta").Scan(&events, &cards, &watermark))
	require.Equal(t, []int{0, 0, 0}, []int{events, cards, watermark})
}

func TestDecisionProjection_TransportConfigured_PrecedesLocalScan(t *testing.T) {
	for _, hub := range []bool{true, false} {
		s, err := NewWithDecisionTransports(filepath.Join(t.TempDir(), "db"), slog.Default(), func() (bool, bool, error) { return hub, true, nil })
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, s.Close()) })
		seedRecoveryMachineHash(t, s)
		require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
			return emitEvent(t.Context(), tx, emitParams{NodeID: "MTIX-1", Author: "asker", OpType: model.OpComment, Payload: json.RawMessage(decisionComment)})
		}))
		var at sql.NullString
		// An attached board waits for transport completion despite its local write.
		const baseline = "SELECT baseline_at FROM decision_local_meta WHERE id=1"
		require.NoError(t, s.QueryRow(t.Context(), baseline).Scan(&at))
		require.False(t, at.Valid)
		require.NoError(t, s.CompleteDecisionCatchUp(t.Context(), true))
		require.NoError(t, s.QueryRow(t.Context(), baseline).Scan(&at))
		require.Equal(t, !hub, at.Valid)
	}
}

func TestDecisionProjection_TicketReferences_UseIndex(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
		return emitEvent(t.Context(), tx, emitParams{NodeID: "MTIX-1", Author: "asker", OpType: model.OpComment, Payload: json.RawMessage(decisionComment)})
	}))
	for _, tc := range []struct {
		idx       int
		uid, path string
	}{{0, "u", "MTIX-1.1"}, {1, "p", "MTIX-1"}} {
		var uid, path string
		// Resolve both parallel immutable references by their ordinal position.
		require.NoError(t, db.QueryRow("SELECT ref_uid,ref_path FROM decision_ticket_refs WHERE idx=?", tc.idx).Scan(&uid, &path))
		require.Equal(t, tc.uid, uid)
		require.Equal(t, tc.path, path)
	}
	for _, column := range []string{"ref_uid", "ref_path"} {
		var count int
		// Each lookup needs an index starting with the appropriate column.
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM pragma_index_list(?) l JOIN pragma_index_info(l.name) i
			WHERE i.seqno=0 AND i.name=?`, "decision_ticket_refs", column).Scan(&count))
		require.Positive(t, count, column)
	}
}

func TestDecisionProjection_LocalBaseline_RequiresNonemptyScan(t *testing.T) {
	relay := true
	s, err := NewWithDecisionTransports(filepath.Join(t.TempDir(), "db"), slog.Default(), func() (bool, bool, error) { return false, relay, nil })
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	seedRecoveryMachineHash(t, s)
	emit := func() {
		require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
			return emitEvent(t.Context(), tx, emitParams{NodeID: "MTIX-1", Author: "asker", OpType: model.OpComment, Payload: json.RawMessage(decisionComment)})
		}))
	}
	emit()
	relay = false
	require.NoError(t, s.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
	var at sql.NullString
	// Detaching a transport does not turn an unrelated write into a nonempty scan.
	const baseline = "SELECT baseline_at FROM decision_local_meta WHERE id=1"
	require.NoError(t, s.QueryRow(t.Context(), baseline).Scan(&at))
	require.False(t, at.Valid)
	emit()
	require.NoError(t, s.QueryRow(t.Context(), baseline).Scan(&at))
	require.True(t, at.Valid)
}

func decisionFactTimes(t *testing.T, db *sql.DB, request string) [4]string {
	t.Helper()
	var result [4]string
	// Compare exact local timestamps on both sides of a rebuild.
	require.NoError(t, db.QueryRow(`SELECT seen_at,written_at,baseline_at,acked_at FROM decision_first_seen
			JOIN decision_local_writes USING(event_id) CROSS JOIN decision_local_meta
			JOIN decision_acks ON decision_acks.decision_id=event_id WHERE event_id=?`, request).
		Scan(&result[0], &result[1], &result[2], &result[3]))
	return result
}

func TestDecisionTicket_OpenWithGap_FlagsReadsUntilCommit(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	ctx := t.Context()
	const id = "00000000-04d2-7000-8000-000000000000"
	require.NoError(t, s.WithTx(ctx, func(tx *sql.Tx) error {
		return emitEvent(ctx, tx, emitParams{EventID: id, NodeID: "MTIX-1", Author: "asker", OpType: model.OpComment, Payload: json.RawMessage(decisionComment)})
	}))
	_, err := db.Exec(`CREATE TEMP TABLE gap AS SELECT * FROM sync_events WHERE event_id='00000000-04d2-7000-8000-000000000000';
UPDATE temp.gap SET event_id='00000000-04d3-7000-8000-000000000000';
INSERT INTO sync_events SELECT * FROM temp.gap`)
	require.NoError(t, err)
	// The repair on open fails, so the gap is still there when the reader starts.
	_, err = db.Exec(`CREATE TRIGGER block_repair BEFORE UPDATE ON decision_index_meta
BEGIN SELECT RAISE(ABORT, 'repair blocked'); END`)
	require.NoError(t, err)
	reader, err := New(s.dbPath, s.logger)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reader.Close()) })
	check := func(want bool) {
		t.Helper()
		_, _, pending, err := reader.DecisionTicket(ctx, id)
		require.NoError(t, err)
		require.Equal(t, want, pending)
		j, err := reader.LoadDecisionJournal(ctx, id)
		require.NoError(t, err)
		require.Equal(t, want, j.Rebuilding)
	}
	check(true)
	_, err = db.Exec("DROP TRIGGER block_repair")
	require.NoError(t, err)
	stop := errors.New("abort")
	require.ErrorIs(t, reader.withLocalTx(ctx, func(*sql.Tx) error { return stop }), stop)
	check(true)
	require.NoError(t, reader.CatchUpDecisionIndex(ctx))
	check(false)
}
