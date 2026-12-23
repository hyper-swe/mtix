// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	sqliteDriver "modernc.org/sqlite"
)

func TestWidenQuarantine_CancelledCopy_ReportsOnlyCause(t *testing.T) {
	s := newInternalTestStore(t)
	armWidenFault(t, s)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := s.widenQuarantineWith(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "CREATE TABLE sync_quarantine_widened (event_id TEXT)"); err != nil {
			return err
		}
		cancel()
		// Make the second rollback deterministic whichever side finishes first.
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			return err
		}
		return ctx.Err()
	})
	require.ErrorIs(t, err, context.Canceled)
	require.NotErrorIs(t, err, sql.ErrTxDone)
	require.NotContains(t, err.Error(), "rollback:")
	var count int
	require.NoError(t, s.writeDB.QueryRowContext(t.Context(),
		"SELECT count(*) FROM sqlite_schema WHERE name='sync_quarantine_widened'").Scan(&count))
	require.Zero(t, count)
	require.NoError(t, s.writeDB.QueryRowContext(t.Context(),
		"SELECT count(*) FROM sync_quarantine WHERE event_id='e1'").Scan(&count))
	require.Equal(t, 1, count)
}

func TestWidenQuarantine_RollbackFailure_PreservesBothErrors(t *testing.T) {
	s := newInternalTestStore(t)
	armWidenFault(t, s)
	cause := errors.New("copy failed")
	err := s.widenQuarantineWith(t.Context(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(t.Context(), "ROLLBACK"); err != nil {
			return err
		}
		return cause
	})
	require.ErrorIs(t, err, cause)
	require.ErrorContains(t, err, "rollback:")
	var driverErr *sqliteDriver.Error
	require.ErrorAs(t, err, &driverErr)
}
