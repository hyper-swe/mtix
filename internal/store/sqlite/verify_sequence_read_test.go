// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// verifySequenceReadSQL is the per-key counter read verifySequences runs.
const verifySequenceReadSQL = "SELECT value FROM sequences WHERE key = ?"

// failingQueryConn fails one exact query with err and forwards every other
// statement to the native connection.
type failingQueryConn struct {
	snapshotNativeConn
	query string
	err   error
}

func (c *failingQueryConn) QueryContext(
	ctx context.Context, query string, args []driver.NamedValue,
) (driver.Rows, error) {
	if query == c.query {
		return nil, c.err
	}
	return c.snapshotNativeConn.QueryContext(ctx, query, args)
}

// useFailingReadPool points the store's read pool at a connection that fails
// the given query, restoring the real pool at cleanup.
func useFailingReadPool(t *testing.T, s *Store, query string, failure error) {
	t.Helper()
	db := sql.OpenDB(&snapshotConnector{path: s.dbPath, wrap: func(c snapshotNativeConn) snapshotNativeConn {
		return &failingQueryConn{snapshotNativeConn: c, query: query, err: failure}
	}})
	original := s.readDB
	s.readDB = newReadPool(db)
	t.Cleanup(func() {
		s.readDB = original
		require.NoError(t, db.Close())
	})
}

// TestVerifySequences_CounterRead_ErrorVersusMissing pins MTIX-298: a driver
// error on the counter read is returned with context and an intact error
// chain, while a truly missing or NULL counter keeps the missing-sequence
// diagnostic.
func TestVerifySequences_CounterRead_ErrorVersusMissing(t *testing.T) {
	readErr := errors.New("injected counter read failure")
	tests := []struct {
		name    string
		setup   []string
		failure error
		wantErr bool
		wantMsg []string
	}{
		{name: "SELECT value FROM sequences driver error", failure: readErr, wantErr: true},
		{name: "counter at max is healthy"},
		{
			name:    "missing counter row",
			setup:   []string{"DELETE FROM sequences"},
			wantMsg: []string{"sequence_check: missing sequence for key V: (max_seq=1)"},
		},
		{
			name: "NULL counter value",
			setup: []string{
				"DROP TABLE sequences",
				"CREATE TABLE sequences (key TEXT PRIMARY KEY, value INTEGER)",
				"INSERT INTO sequences (key, value) VALUES ('V:', NULL)",
			},
			wantMsg: []string{"sequence_check: missing sequence for key V: (max_seq=1)"},
		},
		{
			name:    "counter behind max",
			setup:   []string{"UPDATE sequences SET value = 0 WHERE key = 'V:'"},
			wantMsg: []string{"sequence_check: key V: stored=0 < max_seq=1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInternalTestStore(t)
			ctx := t.Context()
			require.NoError(t, s.CreateNode(ctx, makeTestNode("V-1", "", "V", "Root", 0, 1, time.Now().UTC())))
			// CreateNode does not write the counter; set the healthy baseline.
			_, err := s.WriteDB().ExecContext(ctx,
				"INSERT OR REPLACE INTO sequences (key, value) VALUES ('V:', 1)")
			require.NoError(t, err)
			for _, stmt := range tt.setup {
				_, err := s.WriteDB().ExecContext(ctx, stmt)
				require.NoError(t, err)
			}
			if tt.failure != nil {
				useFailingReadPool(t, s, verifySequenceReadSQL, tt.failure)
			}

			result, err := s.Verify(ctx)
			if tt.wantErr {
				require.ErrorIs(t, err, tt.failure)
				require.ErrorContains(t, err, "sequence check: query sequence V:")
				assert.Nil(t, result)
				return
			}
			require.NoError(t, err)
			healthy := len(tt.wantMsg) == 0
			assert.Equal(t, healthy, result.SequenceOK)
			assert.Equal(t, healthy, result.AllPassed)
			assert.Equal(t, tt.wantMsg, result.Errors)
		})
	}
}
