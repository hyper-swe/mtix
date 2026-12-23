// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
)

// probeDecisionTx runs the damage inside a transaction that is rolled back, so
// the store stays intact and the helper under test sees the damaged schema.
func probeDecisionTx(t *testing.T, damage ...string) (*Store, *sql.Tx) {
	t.Helper()
	return openDecisionProbe(t, false, damage)
}

// openDecisionProbe is probeDecisionTx with an optional ticket MTIX-1 created
// (and committed) before the probing transaction begins.
func openDecisionProbe(t *testing.T, withTicket bool, damage []string) (*Store, *sql.Tx) {
	t.Helper()
	s, err := New(filepath.Join(t.TempDir(), "db"), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	if withTicket {
		seedRecoveryMachineHash(t, s)
		require.NoError(t, s.CreateNode(t.Context(), projectNode("MTIX-1", 1, "ticket")))
	}
	tx, err := s.writeDB.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	for _, stmt := range damage {
		_, err = tx.ExecContext(t.Context(), stmt)
		require.NoError(t, err, stmt)
	}
	return s, tx
}

const swapSyncEvents = "ALTER TABLE sync_events RENAME TO sync_events_gone"

// A journal view holding one delete that names the ticket by uid but carries
// another path and an unreadable node id. The ticket snapshot (it matches by
// path) never reads that column; the held-deletes read (it also matches by uid)
// does, and fails.
const deleteViewWithUnreadableNode = `CREATE VIEW sync_events AS SELECT 'e1' AS event_id, 'delete' AS op_type,
	(SELECT uid FROM nodes WHERE id = 'MTIX-1') AS uid, abs(-9223372036854775807 - 1) AS node_id, '{"path":"OTHER"}' AS payload`

// A failing held-deletes read aborts the raise before the Build callback runs,
// so a ticket that may be deleted can never receive a request.
func TestDecisionWriteTx_HeldDeletesReadFails_AbortsBeforeBuild(t *testing.T) {
	s, tx := openDecisionProbe(t, true, []string{swapSyncEvents, deleteViewWithUnreadableNode})
	built := false

	_, err := s.writeDecisionTx(t.Context(), tx, "MTIX-1", DecisionCommentWrite{TicketID: "MTIX-1", Author: "alice", To: "bob",
		Build: func(DecisionCommentBuild) (DecisionCommentBuilt, error) {
			built = true
			return DecisionCommentBuilt{}, nil
		}})

	require.ErrorContains(t, err, "held ticket delete")
	require.False(t, built)
}

// heldTicketDeletes feeds the raise refusal for a deleted ticket (ADR-008
// section 3.5). A failing read must stop the raise, never report "no deletes".
func TestDecisionHeldTicketDeletes_DamagedJournal_ReturnsWrappedError(t *testing.T) {
	ticket := model.DecisionTicket{UID: "u", Ancestors: []string{"p"}, Paths: []string{"MTIX-1"}}
	cases := []struct {
		name   string
		damage []string
		want   string
	}{
		{"query", []string{swapSyncEvents}, "query held ticket deletes"},
		{"scan", []string{swapSyncEvents,
			`CREATE VIEW sync_events AS SELECT 'e1' AS event_id, 'delete' AS op_type, 'u' AS uid, NULL AS node_id, '{"path":"MTIX-1"}' AS payload`},
			"read held ticket delete"},
		{"iterate", []string{swapSyncEvents,
			`CREATE VIEW sync_events AS SELECT 'e1' AS event_id, 'delete' AS op_type, abs(-9223372036854775807 - 1) AS uid, 'MTIX-1' AS node_id, '{}' AS payload`},
			"held ticket delete"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, tx := probeDecisionTx(t, tc.damage...)

			got, err := heldTicketDeletes(t.Context(), tx, ticket)

			require.ErrorContains(t, err, tc.want)
			require.Empty(t, got)
		})
	}
}

// A held delete without a path in its payload still names the ticket by the
// envelope node id, and a delete carrying a path reports it.
func TestDecisionHeldTicketDeletes_PathAndLegacyDeletes_AreReturned(t *testing.T) {
	_, tx := probeDecisionTx(t, swapSyncEvents,
		`CREATE VIEW sync_events AS SELECT 'e1' AS event_id, 'delete' AS op_type, '' AS uid, 'MTIX-1' AS node_id, '{"path":"MTIX-1","cascade":true}' AS payload
		 UNION ALL SELECT 'e2', 'delete', 'u', 'MTIX-2', 'not json'`)

	got, err := heldTicketDeletes(t.Context(), tx, model.DecisionTicket{UID: "u", Paths: []string{"MTIX-1"}})

	require.NoError(t, err)
	require.Len(t, got, 2)
	paths := 0
	for _, d := range got {
		if d.Path != nil {
			paths++
			require.Equal(t, "MTIX-1", *d.Path)
			require.True(t, d.Cascade)
		}
	}
	require.Equal(t, 1, paths, "only the payload with a path reports one")
}

// ackDecisionRequest runs after the journal event is stored; a failing inbox
// lookup must abort the whole write, not skip the ack.
func TestDecisionAckRequest_DamagedJournal_ReturnsWrappedError(t *testing.T) {
	s, tx := probeDecisionTx(t, swapSyncEvents)

	err := s.ackDecisionRequest(t.Context(), tx, DecisionCommentWrite{AckAgent: "bob", AckEvent: "e1"})

	require.ErrorContains(t, err, "find request inbox entry")
}

func TestDecisionAckRequest_WithoutAckTarget_IsNoop(t *testing.T) {
	s, tx := probeDecisionTx(t)

	require.NoError(t, s.ackDecisionRequest(t.Context(), tx, DecisionCommentWrite{}))
	require.NoError(t, s.ackDecisionRequest(t.Context(), tx, DecisionCommentWrite{AckAgent: "bob"}))
}

// The annotation read fails on a damaged nodes table with a wrapped cause, and
// a missing or soft-deleted node is NOT_FOUND rather than a silent no-op.
func TestDecisionAppendAnnotation_DamagedNodes_ReturnsWrappedError(t *testing.T) {
	cases := []struct {
		name   string
		damage []string
		want   string
		is     error
	}{
		{"column", []string{"ALTER TABLE nodes RENAME COLUMN annotations TO annotations_gone"}, "read annotations for MTIX-1", nil},
		{"missing-node", nil, "", model.ErrNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, tx := probeDecisionTx(t, tc.damage...)

			err := appendDecisionAnnotation(t.Context(), tx, "MTIX-1", model.Annotation{ID: "a1", Author: "bob", Text: "x"})

			require.Error(t, err)
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
			}
			if tc.is != nil {
				require.ErrorIs(t, err, tc.is)
			}
		})
	}
}
