// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// fenceBoard is a board with one request C (asker agent-a, to user-1) and a fence
// token taken after it (MTIX-219.46).
func fenceBoard(t *testing.T) (s *sqlite.Store, card string, fence func(authors ...string) *sqlite.DecisionFence) {
	t.Helper()
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	card = raiseDecisionAs(t, s, "MTIX-1", "agent-a", "user-1", "rk", "")
	token, err := s.DecisionFenceToken(t.Context())
	require.NoError(t, err)
	require.Positive(t, token.Rowid, "the token covers the request")
	return s, card, func(authors ...string) *sqlite.DecisionFence {
		f := token
		f.Authors, f.Watch = authors, []string{card}
		return &f
	}
}

func fenceRaise(t *testing.T, s *sqlite.Store, author, key string) {
	t.Helper()
	_, err := s.WriteDecisionComment(t.Context(), sqlite.DecisionCommentWrite{TicketID: "MTIX-1", Author: author, To: "user-1",
		Build: func(b sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			return sqlite.DecisionCommentBuilt{Payload: requestJSON(t, b.Ticket, key), Body: "Decision?"}, nil
		}})
	require.NoError(t, err)
}

func fenceAck(t *testing.T, s *sqlite.Store, card string, f *sqlite.DecisionFence) error {
	t.Helper()
	return s.RecordDecisionAck(t.Context(), card, "viewer-1", "set_aside", time.Now().UTC(), f)
}

func requireFenceMoved(t *testing.T, s *sqlite.Store, card string, f *sqlite.DecisionFence) {
	t.Helper()
	require.ErrorIs(t, fenceAck(t, s, card, f), sqlite.ErrDecisionFenceMoved)
	j, err := s.LoadDecisionJournal(t.Context(), card)
	require.NoError(t, err)
	require.Empty(t, j.Acks, "a moved fence writes nothing")
}

func TestDecisionFence_MovedByAnEventOfAFencedAuthor(t *testing.T) {
	s, card, fence := fenceBoard(t)
	fenceRaise(t, s, "agent-b", "rk2")
	requireFenceMoved(t, s, card, fence("viewer-1", "agent-b"))
}

func TestDecisionFence_MovedByAnEventOnAWatchedCard(t *testing.T) {
	s, card, fence := fenceBoard(t)
	_, err := s.WriteDecisionComment(t.Context(), sqlite.DecisionCommentWrite{Target: card, RequestSHA256: provenDigest(t, s, card), Author: "user-1", To: "agent-a",
		Build: func(sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			return sqlite.DecisionCommentBuilt{Payload: answerJSON(t, card, "ak"), Body: "Answer"}, nil
		}})
	require.NoError(t, err)
	requireFenceMoved(t, s, card, fence("viewer-1"))
}

func TestDecisionFence_MovedByARebuild(t *testing.T) {
	s, card, fence := fenceBoard(t)
	f := fence("viewer-1")
	require.NoError(t, s.ReindexDecisions(t.Context()))
	token, err := s.DecisionFenceToken(t.Context())
	require.NoError(t, err)
	require.Equal(t, f.Rowid, token.Rowid, "a rebuild alone writes no decision event")
	require.NotEqual(t, f.Rebuilt, token.Rebuilt, "the rebuild stamp moved")
	requireFenceMoved(t, s, card, f)
}

// Authors and card ids from sync are the bytes received, valid UTF-8 or not
// (MTIX-187.7.15): the fence matches those exact bytes, and the replacement
// character that a plain JSON list would put in their place matches nothing.
func TestDecisionFence_MatchesTheExactBytesOfAuthorAndCard(t *testing.T) {
	const author, target = "agent-\xffb", "card\xff"
	tests := []struct {
		name           string
		authors, watch []string
		moved          bool
	}{
		{"author", []string{author}, nil, true},
		{"card", nil, []string{target}, true},
		{"replacement character", []string{"agent-\uFFFDb"}, []string{"card\uFFFD"}, false},
		{"empty lists", nil, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, card, fence := fenceBoard(t)
			fenceRaise(t, s, "agent-b", "rk2")
			require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
				_, err := tx.ExecContext(t.Context(), "UPDATE decision_events SET author=?, decision_id=? WHERE author='agent-b'", author, target)
				return err
			}))
			f := fence(tt.authors...)
			f.Watch = tt.watch
			if tt.moved {
				requireFenceMoved(t, s, card, f)
				return
			}
			require.NoError(t, fenceAck(t, s, card, f))
		})
	}
}

// An event by an unfenced author on another card leaves the fence in place:
// the write goes through (the fence is not "any decision event").
func TestDecisionFence_NotMovedByAnotherAuthorOnAnotherCard(t *testing.T) {
	s, card, fence := fenceBoard(t)
	fenceRaise(t, s, "agent-b", "rk2")
	require.NoError(t, fenceAck(t, s, card, fence("viewer-1", "agent-a")))
	j, err := s.LoadDecisionJournal(t.Context(), card)
	require.NoError(t, err)
	require.Len(t, j.Acks, 1)
}

// A damaged index must stop a write with a named cause, never let it through
// on an unchecked fence or an index that was not caught up (MTIX-219.16 review F4).
func TestDecisionFenceAndCatchUp_DamagedState_SurfaceWrappedErrors(t *testing.T) {
	token := func(t *testing.T, f decisionDamageFixture) error {
		_, err := f.s.DecisionFenceToken(t.Context())
		return err
	}
	check := func(t *testing.T, f decisionDamageFixture) error {
		return f.s.RecordDecisionAck(t.Context(), f.req, "user-1", "closed", time.Now().UTC(), &sqlite.DecisionFence{Authors: []string{"user-1"}, Watch: []string{f.req}})
	}
	catchUp := func(t *testing.T, f decisionDamageFixture) error { return f.s.CatchUpDecisionIndex(t.Context()) }
	closed := func(t *testing.T, f decisionDamageFixture) error {
		require.NoError(t, f.s.Close())
		return f.s.CatchUpDecisionIndex(t.Context())
	}
	for _, tc := range []struct {
		name   string
		damage []string
		op     func(*testing.T, decisionDamageFixture) error
		want   string
	}{
		{"token", []string{"DROP TABLE decision_events"}, token, "read decision fence"},
		{"check in the write", []string{"DROP TABLE decision_events"}, check, "check decision fence"},
		{"position probe", []string{"DROP TABLE decision_events"}, catchUp, "check decision index position: check decision index identity"},
		{"position of a closed store", nil, closed, "check decision index position"},
		{"catch-up write", []string{"DELETE FROM decision_index_meta", "ALTER TABLE decision_local_meta RENAME COLUMN baseline_at TO baseline_gone"}, catchUp, "read decision scan position"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDecisionDamageFixture(t)
			f.damage(t, tc.damage...)
			require.ErrorContains(t, tc.op(t, f), tc.want)
		})
	}
}
