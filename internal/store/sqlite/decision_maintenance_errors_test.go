// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// MTIX-219.36: the two writes to the connection-local decision witness return
// their failure wrapped with context. A TEMP trigger, created inside the probing
// transaction and rolled back with it, makes exactly that write fail.
func TestDecisionWitnessWrites_FailuresSurfaceWrapped(t *testing.T) {
	for _, tc := range []struct {
		name, trigger, want string
		row                 bool // the UPDATE needs a witness row to fire on
		run                 func(ctx context.Context, s *Store, tx *sql.Tx) error
	}{
		{
			"record witness", "BEFORE INSERT", "record decision writer witness", false,
			func(ctx context.Context, _ *Store, tx *sql.Tx) error {
				_, err := decisionJournalWork(ctx, tx)
				return err
			},
		},
		{
			"consume work", "BEFORE UPDATE", "consume decision work", true,
			func(ctx context.Context, s *Store, tx *sql.Tx) error {
				_, err := s.prepareDecisionWrite(ctx, tx, decisionScan)
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := New(filepath.Join(t.TempDir(), "db"), slog.Default())
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, s.Close()) })

			tx, err := s.writeDB.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback() }()
			stmts := []string{
				`CREATE TEMP TABLE IF NOT EXISTS decision_checked(id INTEGER PRIMARY KEY, version INTEGER, work INTEGER)`,
				`DELETE FROM temp.decision_checked`, // no cached probe, so the witness is written again
			}
			if tc.row {
				stmts = append(stmts, `INSERT INTO temp.decision_checked VALUES(1,-1,1)`)
			}
			stmts = append(stmts, `CREATE TEMP TRIGGER witness_probe `+tc.trigger+` ON decision_checked BEGIN SELECT RAISE(ABORT, 'witness probe'); END`)
			for _, stmt := range stmts {
				_, err = tx.ExecContext(t.Context(), stmt)
				require.NoError(t, err, stmt)
			}

			err = tc.run(t.Context(), s, tx)

			require.ErrorContains(t, err, tc.want+": ")
			cause := errors.Unwrap(err)
			require.NotNil(t, cause, "the cause is wrapped, not flattened")
			require.ErrorContains(t, cause, "witness probe")
			require.ErrorIs(t, err, cause)
		})
	}
}
