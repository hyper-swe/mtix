// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// shortOf is the d-xxxxxxxx short id of a request event id (ADR-008 section 2.1).
func shortOf(id string) string { return fmt.Sprintf("d-%x", sha256.Sum256([]byte(id)))[:10] }

// TestResolveDecisionRef_AmbiguousPrefix_ListsCandidateShortIDs pins that an
// ambiguous reference carries the short ids it matches (MTIX-219.9 section 2.1)
// and still reads as an invalid-input error.
func TestResolveDecisionRef_AmbiguousPrefix_ListsCandidateShortIDs(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	const a = "01941f29-7c00-7000-8000-000000000004"
	const b = "01941f29-7c00-7000-8000-000000000029"
	node, err := s.GetNode(t.Context(), "MTIX-1")
	require.NoError(t, err)
	for i, id := range []string{a, b} {
		payload, err := json.Marshal(map[string]any{
			"author_id": "agent-1", "to": "user-1", "body": "Review?",
			"decision": map[string]any{"v": 1, "kind": "request", "request_key": id, "question": "Review?",
				"ticket": model.DecisionTicket{UID: node.UID, Ancestors: []string{}, Paths: []string{node.ID}, PathMatch: []bool{true}}},
		})
		require.NoError(t, err)
		seq := int64(11 + i)
		event := &model.SyncEvent{EventID: id, ProjectPrefix: "MTIX", NodeID: node.ID, UID: node.UID, OpType: model.OpComment,
			Payload: payload, WallClockTS: 1735689600000, LamportClock: seq, VectorClock: model.VectorClock{"agent-1": seq},
			AuthorID: "agent-1", AuthorMachineHash: "0123456789abcdef", SyncStatus: model.SyncStatusApplied}
		require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error { return s.IdempotentApply(t.Context(), tx, event) }))
	}
	require.NotEqual(t, shortOf(a), shortOf(b))

	_, err = s.ResolveDecisionRef(t.Context(), a[:8])
	var amb *sqlite.DecisionAmbiguousError
	require.True(t, errors.As(err, &amb), "got %v", err)
	require.ElementsMatch(t, []string{shortOf(a), shortOf(b)}, amb.ShortIDs)
	require.ErrorIs(t, err, model.ErrInvalidInput)
	require.Contains(t, err.Error(), shortOf(a))
}

// TestResolveDecisionRef_ShortIDPrefix_ResolvesWhenUnique pins section 2.1: a
// short id prefix (d- and at least one character) resolves when exactly one
// request matches, is ambiguous when several do, and an exact short id wins.
func TestResolveDecisionRef_ShortIDPrefix_ResolvesWhenUnique(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	a := raiseDecisionAs(t, s, "MTIX-1", "agent-1", "user-1", "a", "")
	b := raiseDecisionAs(t, s, "MTIX-1", "agent-1", "user-1", "b", "")
	sa, sb := shortOf(a), shortOf(b)

	n := 3 // d- plus one character
	for sa[:n] == sb[:n] {
		n++
	}
	got, err := s.ResolveDecisionRef(t.Context(), sa[:n])
	require.NoError(t, err)
	require.Equal(t, a, got, "the shortest prefix that separates the two resolves")

	got, err = s.ResolveDecisionRef(t.Context(), sb)
	require.NoError(t, err)
	require.Equal(t, b, got, "an exact short id is never ambiguous")

	if n > 3 {
		_, err = s.ResolveDecisionRef(t.Context(), sa[:n-1])
		require.ErrorIs(t, err, sqlite.ErrDecisionAmbiguous, "the shared prefix matches both")
	}
	_, err = s.ResolveDecisionRef(t.Context(), "d-")
	require.ErrorIs(t, err, model.ErrNotFound, "a bare d- is not a reference")
}

// TestLoadDecisionJournal_NamesTheRequestsTicket pins that the journal carries
// the request's node id for the TICKET column.
func TestLoadDecisionJournal_NamesTheRequestsTicket(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	id := raiseDecisionAs(t, s, "MTIX-1", "agent-1", "user-1", "a", "")

	j, err := s.LoadDecisionJournal(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, "MTIX-1", j.NodeID)
}

func TestResolveDecisionRef_TruncatedCandidatesUseFullIDs(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	var ids []string
	for i := range 7 {
		ids = append(ids, raiseDecisionAs(t, s, "MTIX-1", "agent-1", "user-1", fmt.Sprintf("key-%d", i), ""))
	}
	slices.Sort(ids)
	for i, id := range ids {
		// The second occurrence is beyond both the display limit and lookahead.
		label := fmt.Sprintf("d-a%07x", i%6)
		_, err := db.ExecContext(t.Context(), "UPDATE decision_index SET short_id=? WHERE decision_id=?", label, id)
		require.NoError(t, err)
	}
	_, err := s.ResolveDecisionRef(t.Context(), "d-a")
	var amb *sqlite.DecisionAmbiguousError
	require.ErrorAs(t, err, &amb)
	require.Equal(t, ids[:5], amb.ShortIDs)
}
