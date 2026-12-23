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

func TestWithLocalTx_CancelledWrite_NoSecondRollbackFailure(t *testing.T) {
	s := newInternalTestStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := s.withLocalTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO meta(key,value) VALUES('cancel_test','pending')"); err != nil {
			return err
		}
		cancel()
		// Synchronize with database/sql: either side may finish the rollback.
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			return err
		}
		return ctx.Err()
	})
	require.ErrorIs(t, err, context.Canceled)
	require.NotErrorIs(t, err, sql.ErrTxDone)
	require.NotContains(t, err.Error(), "rollback failed")
	var value string
	require.ErrorIs(t, s.QueryRow(t.Context(), "SELECT value FROM meta WHERE key='cancel_test'").Scan(&value), sql.ErrNoRows)
}

func TestWithLocalTx_DriverRollbackFailure_PreservesBothErrors(t *testing.T) {
	s := newInternalTestStore(t)
	cause := errors.New("write interrupted")
	err := s.withLocalTx(t.Context(), func(tx *sql.Tx) error {
		// End SQLite's transaction without telling database/sql. The driver
		// then reports a genuine error when the wrapper requests rollback.
		if _, err := tx.ExecContext(t.Context(), "ROLLBACK"); err != nil {
			return err
		}
		return cause
	})
	require.ErrorIs(t, err, cause)
	require.ErrorContains(t, err, "rollback failed")
	var driverErr *sqliteDriver.Error
	require.ErrorAs(t, err, &driverErr)
}
