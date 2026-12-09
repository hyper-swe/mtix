// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
)

func TestDecisionProjection_DamagedComment(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
		return emitEvent(t.Context(), tx, emitParams{NodeID: "MTIX-1", Author: "agent", OpType: model.OpComment, Payload: json.RawMessage(decisionComment)})
	}))
	// A damaged historical comment is still a journal row.
	_, err := db.Exec("UPDATE sync_events SET payload='broken'; UPDATE decision_index_meta SET projector_version=0")
	require.NoError(t, err)
	reopened, err := New(s.dbPath, s.logger)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reopened.Close()) })
	require.NoError(t, reopened.WithTx(t.Context(), func(tx *sql.Tx) error {
		_, writeErr := tx.Exec("INSERT INTO meta(key,value) VALUES('unrelated','yes')")
		return writeErr
	}))
	check := func() {
		var count int
		var atTail bool
		// The bad row advances the watermark without becoming a card.
		require.NoError(t, db.QueryRow("SELECT (SELECT count(*) FROM decision_events),m.watermark_rowid=e.rowid AND m.watermark_event_id=e.event_id FROM decision_index_meta m CROSS JOIN sync_events e").Scan(&count, &atTail))
		require.Zero(t, count)
		require.True(t, atTail)
	}
	check()
	require.NoError(t, reopened.ReindexDecisions(t.Context()))
	check()
}

func TestDecisionProjection_DataVersionGate(t *testing.T) {
	s, db := emitTestStore(t)
	// A deliberately stale version is observable only if the identity probe runs.
	_, err := s.writeDB.Exec("UPDATE decision_index_meta SET projector_version=0")
	require.NoError(t, err)
	write := func() {
		require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
			_, e := tx.Exec("INSERT OR REPLACE INTO meta(key,value) VALUES('writer','own')")
			return e
		}))
	}
	write()
	write()
	var version int
	readVersion := func() {
		require.NoError(t, db.QueryRow("SELECT projector_version FROM decision_index_meta").Scan(&version))
	}
	readVersion()
	require.Zero(t, version)
	_, err = db.Exec("UPDATE meta SET value='foreign' WHERE key='writer'")
	require.NoError(t, err)
	write()
	readVersion()
	require.Equal(t, decisionProjectorVersion, version)
}

func TestDecisionBaseline_CompletedRelaySkipsWriter(t *testing.T) {
	s, _ := emitTestStore(t)
	require.NoError(t, s.CompleteDecisionCatchUp(t.Context(), true))
	require.NoError(t, s.writeDB.Close())
	require.NoError(t, s.CompleteDecisionCatchUp(t.Context(), true))
}

func TestDecisionProjection_MaintenanceFaultsRollBack(t *testing.T) {
	for _, tc := range []struct{ name, damage, want string }{
		{"identity", "ALTER TABLE sync_events RENAME TO unavailable", "check decision index identity"},
		{"watermark", "CREATE TRIGGER deny_watermark BEFORE UPDATE OF watermark_rowid ON decision_index_meta BEGIN SELECT RAISE(ABORT,'watermark refused'); END", "advance decision watermark: constraint failed: watermark refused"},
		{"baseline", "CREATE TRIGGER deny_baseline BEFORE UPDATE ON decision_local_meta BEGIN SELECT RAISE(ABORT,'baseline refused'); END", "set decision baseline: constraint failed: baseline refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db := emitTestStore(t)
			// Seed a gap and change data_version on a separate connection.
			seedCountEvent(t, s, 1, "comment", decisionComment)
			_, err := db.Exec(tc.damage)
			require.NoError(t, err)
			err = s.WithTx(t.Context(), func(tx *sql.Tx) error {
				_, e := tx.Exec("INSERT INTO meta(key,value) VALUES('probe-write','yes')")
				return e
			})
			require.ErrorContains(t, err, tc.want)
			var watermark, cards, markers int
			var at sql.NullString
			// Neither partial maintenance nor the caller's write survived.
			require.NoError(t, db.QueryRow(`SELECT watermark_rowid,baseline_at,(SELECT count(*) FROM decision_events),
 (SELECT count(*) FROM meta WHERE key='probe-write') FROM decision_index_meta JOIN decision_local_meta USING(id)`).Scan(&watermark, &at, &cards, &markers))
			require.Zero(t, watermark)
			require.False(t, at.Valid)
			require.Zero(t, cards)
			require.Zero(t, markers)
		})
	}
}

func TestDecisionProjection_LegacySchemaInstalledOnWrite(t *testing.T) {
	s, db := emitTestStore(t)
	// Simulate a released v4 board whose schema contains no A2 tables.
	for _, table := range []string{"decision_index_meta", "decision_events", "decision_index", "decision_first_seen", "decision_local_meta", "decision_local_writes", "decision_acks", "decision_ticket_refs"} {
		_, err := db.Exec("DROP TABLE " + table)
		require.NoError(t, err)
	}
	reopened, err := New(s.dbPath, s.logger)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reopened.Close()) })
	var tables int
	check := func(want int) {
		require.NoError(t, db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE type='table' AND name LIKE 'decision_%'").Scan(&tables))
		require.Equal(t, want, tables)
	}
	check(0)
	_, _, _, lookupErr := reopened.DecisionTicket(t.Context(), "absent")
	require.ErrorIs(t, lookupErr, sql.ErrNoRows)
	after, readErr := reopened.DecisionSeenAfterBaseline(t.Context(), "absent")
	require.NoError(t, readErr)
	require.False(t, after)
	check(0)
	abort := errors.New("abort first write")
	require.ErrorIs(t, reopened.WithTx(t.Context(), func(*sql.Tx) error { return abort }), abort)
	check(0)
	require.NoError(t, reopened.CompleteDecisionCatchUp(t.Context(), true))
	check(8)
}

func TestDecisionProjection_IdentityFailurePreservesApplyError(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
		return emitEvent(t.Context(), tx, emitParams{NodeID: "MTIX-1", Author: "agent", OpType: model.OpComment, Payload: json.RawMessage(decisionComment)})
	}))
	held := readOneEvent(t, db)
	_, err := db.Exec("ALTER TABLE sync_events RENAME TO unavailable")
	require.NoError(t, err)
	err = applyOnce(t, s, held)
	require.ErrorContains(t, err, held.EventID)
	require.ErrorContains(t, err, "own-event check")
}

func TestDecisionProjection_OpenPreservesBoardBytes(t *testing.T) {
	s, path := newDurabilityTestStore(t)
	seedCountEvent(t, s, 1, "comment", decisionComment)
	require.NoError(t, s.Close())
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	reopened, err := New(path, s.logger)
	require.NoError(t, err)
	require.NoError(t, reopened.Close())
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, sha256.Sum256(before), sha256.Sum256(after))
}

func TestDecisionProjection_FailedRepairsPreserveSnapshot(t *testing.T) {
	for _, tc := range []struct{ name, ddl, want string }{
		{"reset", "CREATE TRIGGER deny_reset BEFORE DELETE ON decision_index BEGIN SELECT RAISE(ABORT,'reset denied'); END", "reset decision projection"},
		{"event", "CREATE TRIGGER deny_event BEFORE INSERT ON decision_events BEGIN SELECT RAISE(ABORT,'event denied'); END", "event denied"},
		{"ticket reference", "CREATE TRIGGER deny_ref BEFORE INSERT ON decision_ticket_refs BEGIN SELECT RAISE(ABORT,'ref denied'); END", "ref denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db := emitTestStore(t)
			seedCountEvent(t, s, 1, "comment", decisionComment)
			require.NoError(t, s.ReindexDecisions(t.Context()))
			_, err := db.Exec(tc.ddl)
			require.NoError(t, err)
			err = s.ReindexDecisions(t.Context())
			require.ErrorContains(t, err, tc.want)
			var id string
			require.NoError(t, db.QueryRow("SELECT decision_id FROM decision_index").Scan(&id))
			require.Equal(t, "count-1", id)
			require.False(t, s.decisions.rebuilding.Load())
		})
	}
}

func TestDecisionProjection_ReaderErrors(t *testing.T) {
	s, _ := emitTestStore(t)
	require.NoError(t, s.readDB.Close())
	_, _, _, err := s.DecisionTicket(t.Context(), "any")
	require.ErrorContains(t, err, "database is closed")
	_, err = s.DecisionSeenAfterBaseline(t.Context(), "any")
	require.ErrorContains(t, err, "database is closed")
	require.ErrorContains(t, s.CompleteDecisionCatchUp(t.Context(), true), "database is closed")
}

func TestDecisionProjection_JournalScanErrors(t *testing.T) {
	s, _ := emitTestStore(t)
	for _, tc := range []struct{ name, ddl, want string }{
		{"missing journal", "ALTER TABLE sync_events RENAME TO unavailable", "read decision journal gap"},
		{"unreadable envelope", `CREATE TEMP VIEW sync_events AS SELECT 1 AS rowid,'event' AS event_id,'comment' AS op_type,NULL AS author_id,'{}' AS payload`, "scan decision journal row"},
		{"bad writer witness", "ALTER TABLE temp.decision_checked RENAME COLUMN work TO unavailable", "sample decision writer data version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := s.withSchemaTx(t.Context(), func(tx *sql.Tx) error {
				if _, e := tx.Exec(tc.ddl); e != nil {
					return e
				}
				if tc.name == "bad writer witness" {
					_, e := decisionJournalWork(t.Context(), tx)
					return e
				}
				return scanDecisions(t.Context(), tx, s.storeClock(), "")
			})
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestDecisionProjection_InvalidRecipientRetained(t *testing.T) {
	s, db := emitTestStore(t)
	seedCountEvent(t, s, 1, "comment", strings.Replace(decisionComment, `"human"`, `[]`, 1))
	seedCountEvent(t, s, 2, "comment", `{"body":"unstructured"}`)
	require.NoError(t, s.ReindexDecisions(t.Context()))
	var id, reason string
	// A malformed addressee invalidates the request without dropping its identity.
	require.NoError(t, db.QueryRow("SELECT decision_id,invalid_reason FROM decision_index").Scan(&id, &reason))
	require.Equal(t, "count-1", id)
	require.Equal(t, "malformed", reason)
}
