// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// openWithLog opens the board and returns what the open logged.
func openWithLog(t *testing.T, path string) (*Store, string) {
	t.Helper()
	var log bytes.Buffer
	s, err := New(path, slog.New(slog.NewTextHandler(&log, nil)))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	return s, log.String()
}

// An open that repairs says so in one log line with the count. An open with a
// current index says nothing.
func TestDecisionOpenRepair_RepairIsLoggedWithItsCount(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	_, logged := openWithLog(t, s.dbPath)
	require.NotContains(t, logged, "decision index repaired on open")

	rewindExec(t, db, "UPDATE decision_index_meta SET projector_version=1")
	_, logged = openWithLog(t, s.dbPath)
	require.Equal(t, 1, strings.Count(logged, "decision index repaired on open"), logged)
	require.Contains(t, logged, fmt.Sprintf("entries=%d", rewindScalar[int](t, db, "SELECT count(*) FROM sync_events")))
}

// A rebuild of an empty journal is a repair too and is logged.
func TestDecisionOpenRepair_EmptyRebuildIsLogged(t *testing.T) {
	s, path := newDurabilityTestStore(t)
	require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), "UPDATE decision_index_meta SET projector_version=1")
		return err
	}))
	_, logged := openWithLog(t, path)
	require.Contains(t, logged, "decision index repaired on open")
	require.Contains(t, logged, "entries=0")
}

// The repair is a write: below the free-space floor it does not start, the
// index stays as it is and reads refuse.
func TestDecisionOpenRepair_RefusedPreflight_LeavesPendingAndRefusesReads(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	rewindExec(t, db, "UPDATE decision_index_meta SET projector_version=1")
	events := rewindScalar[int](t, db, "SELECT count(*) FROM decision_events")

	s.minFreeBytes = math.MaxUint64
	s.decisions.pending.Store(true)
	s.indexDecisionGap(t.Context())

	require.True(t, s.decisions.pending.Load())
	require.ErrorContains(t, s.CheckDecisionRead(t.Context()), "decision index is stale")
	require.Equal(t, 1, rewindScalar[int](t, db, "SELECT projector_version FROM decision_index_meta"))
	require.Equal(t, events, rewindScalar[int](t, db, "SELECT count(*) FROM decision_events"))
}

// A position that could not be checked is unknown: the next read checks again
// and does not answer from a stale index.
func TestDecisionOpenRepair_FailedProbe_NextReadChecksAgain(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	rewindExec(t, db, "UPDATE decision_index_meta SET projector_version=1")
	s.decisions.pending.Store(false)

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	s.markDecisionIndexBehind(cancelled)

	require.True(t, s.decisions.pending.Load())
	require.ErrorContains(t, s.CheckDecisionRead(t.Context()), "decision index is stale")
}

// An open for reading only never writes: a board whose index is behind stays as
// it is, and its decision reads refuse.
func TestDecisionOpenRepair_ReadOnlyOpenNeverWrites(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	rewindExec(t, db, "UPDATE decision_index_meta SET projector_version=1")

	ro, err := openReadOnlyStore(context.Background(), s.dbPath, slog.Default(), defaultOpenRetry(), "macfuse")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, ro.Close()) })
	require.ErrorContains(t, ro.CheckDecisionRead(t.Context()), "decision index is stale")
	require.Error(t, ro.ReindexDecisions(t.Context()), "a read-only store refuses the write")
	require.Equal(t, 1, rewindScalar[int](t, db, "SELECT projector_version FROM decision_index_meta"))
}

// ADR-008 3.3 lines 362 and 370: the watermark never passes a row that was not
// indexed. Another process appends a request after the open, a local write and
// a reopen follow, and both requests are in the index.
func TestDecisionOpenRepair_AppendThenWriteThenReopen_SkipsNoRow(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	const appended = "00000000-04d3-7000-8000-000000000000"
	// One call, so the temporary table lives on one connection.
	rewindExec(t, db, `CREATE TEMP TABLE gap AS SELECT * FROM sync_events WHERE event_id='`+rewindRequest+`';
UPDATE temp.gap SET event_id='`+appended+`';
INSERT INTO sync_events SELECT * FROM temp.gap`)
	require.NoError(t, s.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
	// Before the reopen: the write itself indexed the appended row, so the
	// repair at open cannot hide a scan missed at write time.
	require.Equal(t, 1, rewindScalar[int](t, db, "SELECT count(*) FROM decision_events WHERE event_id=?", appended))
	reopened, err := New(s.dbPath, s.logger)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reopened.Close()) })
	for _, id := range []string{rewindRequest, appended} {
		require.Equal(t, 1, rewindScalar[int](t, db, "SELECT count(*) FROM decision_events WHERE event_id=?", id), id)
	}
	require.Equal(t, appended, rewindScalar[string](t, db, "SELECT watermark_event_id FROM decision_index_meta"))
}

// A caller may open with no logger. The open that repairs logs one line and
// must not panic on it; the other open lines take the same default.
func TestDecisionOpenRepair_NilLogger_RepairDoesNotPanic(t *testing.T) {
	s, path := newDurabilityTestStore(t)
	require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), "UPDATE decision_index_meta SET projector_version=1")
		return err
	}))
	for _, open := range []func() (*Store, error){
		func() (*Store, error) { return New(path, nil) },
		func() (*Store, error) { return NewForDiagnosis(path, nil, nil) },
	} {
		opened, err := open()
		require.NoError(t, err)
		require.NoError(t, opened.Close())
	}
}
