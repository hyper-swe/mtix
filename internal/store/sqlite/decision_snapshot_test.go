// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
)

const snapshotDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func decisionSnapshotFixture(t *testing.T) (*Store, *sql.DB, string) {
	t.Helper()
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	snapshotSeed(t, s)
	require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
		if err := emitEvent(t.Context(), tx, emitParams{EventID: rewindRequest, NodeID: "SNAP-1", OpType: model.OpComment,
			Author: "asker", Payload: json.RawMessage(decisionComment)}); err != nil {
			return err
		}
		return storeDecisionProof(t.Context(), tx, rewindRequest, snapshotDigest, "")
	}))
	var id string
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT decision_id FROM decision_index").Scan(&id))
	return s, db, id
}

func TestDecisionJournalSnapshot(t *testing.T) {
	changes := map[string]string{
		// The rewritten display path has no live node on this replica.
		"rename": "UPDATE sync_events SET node_id='SNAP-2'",
		"rewind": "DELETE FROM decision_local_writes; DELETE FROM decision_local_proofs; DELETE FROM decision_first_seen; DELETE FROM sync_events",
		"proof":  "DELETE FROM decision_local_proofs", // MTIX-219.54 test 11
	}
	for change, statement := range changes {
		t.Run(change, func(t *testing.T) {
			s, db, id := decisionSnapshotFixture(t)
			ctx := t.Context()
			before, err := s.LoadDecisionJournal(ctx, id)
			require.NoError(t, err)
			require.False(t, before.TicketMissing)
			require.Contains(t, before.LocalWrites, id)
			require.Equal(t, map[string]DecisionProofFact{id: {DecisionSHA256: snapshotDigest}}, before.LocalProofs)

			// Commit from a second connection after the event cursor closes,
			// before the first local fact or live ticket lookup.
			calls := 0
			connector := &snapshotConnector{path: s.dbPath, barrierSQL: decisionEventsSQL, afterClose: func() error {
				calls++
				_, err := db.ExecContext(ctx, statement)
				return err
			}}
			wrapped := sql.OpenDB(connector)
			original := s.readDB
			s.readDB = newReadPool(wrapped)
			t.Cleanup(func() { s.readDB = original; require.NoError(t, wrapped.Close()) })
			actual, err := s.LoadDecisionJournal(ctx, id)
			require.NoError(t, err)
			require.Equal(t, 1, calls)
			require.Equal(t, before, actual)
			after, err := s.LoadDecisionJournal(ctx, id)
			if change == "rewind" {
				require.ErrorIs(t, err, model.ErrNotFound)
				return
			}
			require.NoError(t, err)
			require.Equal(t, change == "rename", after.TicketMissing)
			require.Equal(t, change == "proof", len(after.LocalProofs) == 0, "only the next read sees the change")
		})
	}
}

func TestDecisionJournalMissingMapping(t *testing.T) {
	s, db, id := decisionSnapshotFixture(t)
	_, err := db.ExecContext(t.Context(), "DELETE FROM decision_index WHERE decision_id=?", id)
	require.NoError(t, err)
	_, err = s.LoadDecisionJournal(t.Context(), id)
	require.ErrorContains(t, err, "read decision ticket")
}
