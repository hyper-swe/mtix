// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"testing"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// TestDecisionRewriteStamp_ChangesWithATextNotWithANewEvent pins what a kept
// history page relies on (MTIX-219.68): the stamp stands still while decisions
// are added, is empty as soon as a text is replaced, also by another writer, and
// is a new one after the rebuild.
func TestDecisionRewriteStamp_ChangesWithATextNotWithANewEvent(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	stamp := func() string {
		t.Helper()
		v, err := s.DecisionRewriteStamp(t.Context())
		require.NoError(t, err)
		return v
	}
	first := raiseDecisionAs(t, s, "MTIX-1", "agent-a", "user-1", "one", "")
	before := stamp()
	require.NotEmpty(t, before)
	raiseDecisionAs(t, s, "MTIX-1", "agent-a", "user-1", "two", "")
	require.Equal(t, before, stamp(), "a new event replaces no text")

	res, err := db.ExecContext(t.Context(), `UPDATE sync_events SET payload='{}' WHERE event_id=?`, first)
	require.NoError(t, err)
	n, err := res.RowsAffected()
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	require.Empty(t, stamp(), "nothing may be kept until the rebuild")

	require.NoError(t, s.ReindexDecisions(t.Context()))
	require.NotEmpty(t, stamp())
	require.NotEqual(t, before, stamp())
}
