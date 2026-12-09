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

// localDecisionBaseline must surface every read failure other than a missing
// identity row, wrapped with context, instead of treating it as "no baseline"
// (ADR-008 section 3.3: an unset baseline flags nothing, so a swallowed error
// would silently leave closures unflagged forever).
func TestLocalDecisionBaseline_ReadErrorsSurfaceWrapped(t *testing.T) {
	transportErr := errors.New("transport probe failed")
	for _, tc := range []struct {
		name   string
		damage string // statement run inside the probing transaction, rolled back after
		want   string
		is     error
	}{
		{"eligibility", "ALTER TABLE decision_local_meta RENAME COLUMN baseline_at TO baseline_gone", "read decision baseline eligibility", nil},
		{"hub-evidence", "ALTER TABLE applied_events RENAME TO applied_events_gone", "check hub sync evidence", nil},
		{"transports", "", "read decision transports", transportErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failTransports := tc.is != nil
			s, err := NewWithDecisionTransports(filepath.Join(t.TempDir(), "db"), slog.Default(), func() (bool, bool, error) {
				if failTransports {
					return false, false, transportErr
				}
				return false, false, nil
			})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, s.Close()) })
			seedRecoveryMachineHash(t, s)
			failTransports = false
			require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
				return emitEvent(t.Context(), tx, emitParams{NodeID: "MTIX-1", Author: "asker", OpType: model.OpComment, Payload: json.RawMessage(decisionComment)})
			}))
			// Make the board eligible again: a nonempty scan with no baseline.
			_, err = s.writeDB.ExecContext(t.Context(), "UPDATE decision_local_meta SET baseline_at=NULL WHERE id=1")
			require.NoError(t, err)
			failTransports = tc.is != nil

			tx, err := s.writeDB.BeginTx(context.Background(), nil)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback() }()
			if tc.damage != "" {
				_, err = tx.ExecContext(t.Context(), tc.damage)
				require.NoError(t, err)
			}

			err = s.localDecisionBaseline(t.Context(), tx, 0)

			require.Error(t, err)
			require.ErrorContains(t, err, tc.want)
			if tc.is != nil {
				require.ErrorIs(t, err, tc.is)
			}
		})
	}
}
