// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// TestAddressedCommentsSince_SkipsCommentsOnDeletedTickets checks the
// deletion rule in MTIX-219.22 (ADR-008 section 10, like structured cards in section
// 3.4): a comment on a ticket that a journal delete names does not count. The
// delete is matched by uid; only an event without a uid falls back to the
// path. A delete of another ticket that once held the same path does not hide
// the comment.
func TestAddressedCommentsSince_SkipsCommentsOnDeletedTickets(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	for _, n := range [][2]string{{"MTIX-1", ""}, {"MTIX-2", ""}, {"MTIX-3", ""}, {"MTIX-3.1", "MTIX-3"}, {"MTIX-4", ""}, {"MTIX-5", ""}} {
		mustCreateNode(t, s, n[0], n[1])
	}
	t0 := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Hour)
	for _, node := range []string{"MTIX-1", "MTIX-2", "MTIX-3.1", "MTIX-4", "MTIX-5"} {
		require.NoError(t, s.AppendAnnotation(t.Context(), node, model.Annotation{ID: "c-" + node, Author: "writer-a", Addressee: "owner", Text: "DECISION NEEDED: " + node, CreatedAt: t0}))
	}
	require.NoError(t, s.DeleteNode(t.Context(), "MTIX-2", false, "writer-a"))
	require.NoError(t, s.DeleteNode(t.Context(), "MTIX-3", true, "writer-a"))
	require.NoError(t, s.DeleteNode(t.Context(), "MTIX-4", false, "writer-a"))
	require.NoError(t, s.DeleteNode(t.Context(), "MTIX-5", false, "writer-a"))
	// MTIX-4: the delete is of another ticket that held the same path (its uid
	// differs), so the comment still counts.
	_, err := s.WriteDB().ExecContext(t.Context(), `UPDATE sync_events SET uid = 'another-ticket' WHERE op_type = 'delete' AND node_id = 'MTIX-4'`)
	require.NoError(t, err)
	// MTIX-5: a delete written without a uid is matched by its path.
	_, err = s.WriteDB().ExecContext(t.Context(), `UPDATE sync_events SET uid = NULL WHERE op_type = 'delete' AND node_id = 'MTIX-5'`)
	require.NoError(t, err)

	got, err := s.AddressedCommentsSince(t.Context(), t0.Add(-time.Minute))
	require.NoError(t, err)
	var nodes []string
	for _, c := range got {
		nodes = append(nodes, c.NodeID)
	}
	assert.ElementsMatch(t, []string{"MTIX-1", "MTIX-4"}, nodes,
		"MTIX-2 deleted, MTIX-3.1 deleted by its parent's cascade, MTIX-5 deleted (no uid, path match)")
}
