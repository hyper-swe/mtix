// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"crypto/sha256"
	"database/sql"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// MTIX-219.54: an index installed before the proof table existed, current or
// stale, keeps every byte on a diagnose-only open. The table is added, empty,
// by a writable open or by the first write accepted through such a store.
func TestDecisionProofTable_DiagnoseOnlyOpen_WritesNothing(t *testing.T) {
	for name, stale := range map[string]bool{"current index": false, "stale index": true} {
		for _, via := range []string{"writable open", "accepted write"} {
			t.Run(name+", "+via, func(t *testing.T) {
				s, path := newDurabilityTestStore(t)
				require.NoError(t, s.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
				if stale {
					seedCountEvent(t, s, 1, "comment", decisionComment)
				}
				_, err := s.writeDB.ExecContext(t.Context(), `DROP TABLE decision_local_proofs`)
				require.NoError(t, err)
				require.NoError(t, s.Close())
				// Main file, WAL and SHM: which exist and what they hold.
				sum := func() map[string][32]byte {
					sums := map[string][32]byte{}
					for _, suffix := range []string{"", "-wal", "-shm"} {
						data, readErr := os.ReadFile(path + suffix)
						if os.IsNotExist(readErr) {
							continue
						}
						require.NoError(t, readErr)
						sums[suffix] = sha256.Sum256(data)
					}
					return sums
				}

				before := sum()
				diagnosed, err := NewForDiagnosis(path, s.logger, nil)
				require.NoError(t, err)
				require.NoError(t, diagnosed.Close())
				require.Equal(t, before, sum(), "a diagnose-only open keeps every byte")

				var opened *Store
				if via == "writable open" {
					opened, err = New(path, s.logger)
					require.NoError(t, err)
				} else {
					opened, err = NewForDiagnosis(path, s.logger, nil)
					require.NoError(t, err)
					require.NoError(t, opened.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
				}
				var rows int
				require.NoError(t, opened.writeDB.QueryRowContext(t.Context(),
					`SELECT count(*) FROM decision_local_proofs`).Scan(&rows))
				require.Zero(t, rows, "no backfill")
				require.NoError(t, opened.Close())
			})
		}
	}
}
