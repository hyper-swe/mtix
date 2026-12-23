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

// TestAddressedCommentsSince_ReadsAddressedCommentsInJournalOrder pins the
// legacy scan's input (ADR-008 section 10): addressed comments only, at or
// after the cut, in (wall clock, event id) order, with HasDecision set for a
// structured decision comment even when its body starts with the prefix.
func TestAddressedCommentsSince_ReadsAddressedCommentsInJournalOrder(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	t0 := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Hour)
	add := func(id, author, to, text string, at time.Time) {
		require.NoError(t, s.AppendAnnotation(t.Context(), "MTIX-1", model.Annotation{ID: id, Author: author, Addressee: to, Text: text, CreatedAt: at}))
		// The journal stamps the emit time; set the event's wall clock to at.
		_, err := s.WriteDB().ExecContext(t.Context(), `UPDATE sync_events SET wall_clock_ts = ? WHERE op_type = 'comment' AND json_extract(payload, '$.body') = ?`, at.UnixMilli(), text)
		require.NoError(t, err)
	}
	add("too-old", "writer-a", "owner", "DECISION NEEDED: before the cut", t0.Add(-time.Minute))
	add("later", "owner", "writer-a", "yes", t0.Add(2*time.Minute))
	add("plain", "writer-a", "", "DECISION NEEDED: not addressed", t0.Add(time.Minute))
	add("ask", "writer-a", "owner", "DECISION NEEDED: ship it?", t0)
	structured := raiseDecisionAs(t, s, "MTIX-1", "writer-b", "owner", "k", "")

	got, err := s.AddressedCommentsSince(t.Context(), t0)
	require.NoError(t, err)
	byBody := map[string]sqlite.AddressedComment{}
	var order []string
	for _, c := range got {
		byBody[c.Body] = c
		order = append(order, c.Body)
	}
	require.Len(t, got, 3, "%v", order)
	assert.Equal(t, []string{"DECISION NEEDED: ship it?", "yes", "Decision?"}, order, "journal order, the cut is inclusive")

	ask := byBody["DECISION NEEDED: ship it?"]
	assert.Equal(t, "MTIX-1", ask.NodeID)
	assert.Equal(t, "writer-a", ask.Author)
	assert.Equal(t, "owner", ask.To)
	assert.True(t, ask.At.Equal(t0), "At is the event's wall clock: %v", ask.At)
	assert.False(t, ask.HasDecision)
	assert.NotEmpty(t, ask.EventID)

	dec := byBody["Decision?"]
	assert.True(t, dec.HasDecision, "a structured decision comment is marked")
	assert.Equal(t, "writer-b", dec.Author)
	assert.NotEmpty(t, structured)

	none, err := s.AddressedCommentsSince(t.Context(), time.Now().UTC().Add(time.Hour))
	require.NoError(t, err)
	assert.Empty(t, none)
}
