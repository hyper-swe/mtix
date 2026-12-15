// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"testing"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// TestLoadDecisionJournal_DeleteMatchedByPayloadPath_IsLoaded pins ADR-008
// section 3.5 on the read side: a journal delete names a ticket by the path in
// its payload when it has one, as heldTicketDeletes reads it. After a sync
// reconcile --rename-to the envelope node id no longer equals that path, and
// the delete has no uid, so only the payload path still names the ticket.
func TestLoadDecisionJournal_DeleteMatchedByPayloadPath_IsLoaded(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	req := raiseDecisionAs(t, s, "MTIX-1", "alice", "bob", "a", "gate")
	require.NoError(t, s.DeleteNode(t.Context(), "MTIX-1", false, "alice"))

	j, err := s.LoadDecisionJournal(t.Context(), req)
	require.NoError(t, err)
	require.NotEmpty(t, j.Deletes, "control: the unrewritten delete is loaded")

	// A legacy delete (no uid) whose envelope node id a rename rewrote.
	res, err := db.ExecContext(t.Context(),
		`UPDATE sync_events SET uid = NULL, node_id = 'RENAMED-1' WHERE op_type = 'delete'`)
	require.NoError(t, err)
	n, err := res.RowsAffected()
	require.NoError(t, err)
	require.Positive(t, n)

	j, err = s.LoadDecisionJournal(t.Context(), req)
	require.NoError(t, err)
	require.NotEmpty(t, j.Deletes, "the payload path still names the ticket")
}
