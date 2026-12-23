// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// raiseDecisionAs raises a request by asker to addressee with the given key
// and category (the fields the index queries filter on).
func raiseDecisionAs(t *testing.T, s *sqlite.Store, ticketID, asker, addressee, key, category string) string {
	t.Helper()
	res, err := s.WriteDecisionComment(t.Context(), sqlite.DecisionCommentWrite{
		TicketID: ticketID, Author: asker, To: addressee,
		Build: func(b sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			raw, merr := json.Marshal(model.DecisionPayload{
				DecisionHeader: model.DecisionHeader{V: 1, Kind: "request", RequestKey: "rk-" + key + category},
				DecisionRequest: &model.DecisionRequest{Question: "Proceed " + key + "?", Key: key, Category: category, Ticket: b.Ticket,
					Asker: model.DecisionActor{Kind: "agent"}, AnswerableBy: "user", RequiresOutcome: true},
			})
			return sqlite.DecisionCommentBuilt{Payload: raw, Body: "Decision?"}, merr
		},
	})
	require.NoError(t, err)
	return res.EventID
}

// TestResolveDecisionRef_FullShortAndPrefixIds_ResolveOrRefuse pins how a
// person's reference maps to one request (ADR-008 section 2.4 short ids).
func TestResolveDecisionRef_FullShortAndPrefixIds_ResolveOrRefuse(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	a := raiseDecisionAs(t, s, "MTIX-1", "alice", "bob", "a", "")
	fixed := func(old, id string) string {
		_, err := db.ExecContext(t.Context(), "UPDATE sync_events SET event_id=? WHERE event_id=?", id, old)
		require.NoError(t, err)
		require.NoError(t, s.ReindexDecisions(t.Context()))
		return id
	}
	a = fixed(a, "01900000-1234-7000-8000-000000000001")
	short := fmt.Sprintf("d-%x", sha256.Sum256([]byte(a)))[:10]

	for name, ref := range map[string]string{"full id": a, "short id": short} {
		got, err := s.ResolveDecisionRef(t.Context(), ref)
		require.NoError(t, err, name)
		require.Equal(t, a, got, name)
	}
	got, err := s.ResolveDecisionRef(t.Context(), a[:12])
	require.NoError(t, err)
	require.Equal(t, a, got, "a prefix of 8 or more characters resolves")
	_, err = s.ResolveDecisionRef(t.Context(), a[:7])
	require.ErrorIs(t, err, model.ErrNotFound, "a prefix under 8 characters never matches")
	_, err = s.ResolveDecisionRef(t.Context(), "no-such-id")
	require.ErrorIs(t, err, model.ErrNotFound)

	b := raiseDecisionAs(t, s, "MTIX-1", "alice", "bob", "b", "")
	b = fixed(b, "01900000-fffe-7000-8000-000000000002")
	require.Equal(t, a[:8], b[:8])
	_, err = s.ResolveDecisionRef(t.Context(), a[:8])
	require.ErrorIs(t, err, sqlite.ErrDecisionAmbiguous)
	require.ErrorIs(t, err, model.ErrInvalidInput)
}

// TestLoadDecisionJournal_ReadsEventsLocalFactsAcksAndDeletes pins everything
// the service folds for one request, in the order it expects.
func TestLoadDecisionJournal_ReadsEventsLocalFactsAcksAndDeletes(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	req := raiseDecisionAs(t, s, "MTIX-1", "agent-a", "user-1", "a", "gate")
	ans, err := s.WriteDecisionComment(t.Context(), sqlite.DecisionCommentWrite{Target: req, RequestSHA256: provenDigest(t, s, req), Author: "user-1", To: "agent-a", AckAgent: "user-1", AckEvent: req,
		Build: func(sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			return sqlite.DecisionCommentBuilt{Payload: answerJSON(t, req, "ak"), Body: "Answer"}, nil
		}})
	require.NoError(t, err)
	at := time.Date(2026, 12, 2, 8, 30, 0, 0, time.UTC)
	require.NoError(t, s.RecordDecisionAck(t.Context(), req, "user-1", "closed", at, nil))

	j, err := s.LoadDecisionJournal(t.Context(), req)
	require.NoError(t, err)
	require.Len(t, j.Events, 2)
	require.Equal(t, req, j.Events[0].EventID, "the request comes first")
	require.Equal(t, "agent-a", j.Events[0].Author)
	require.Equal(t, "user-1", j.Events[0].To)
	require.Equal(t, ans.EventID, j.Events[1].EventID)
	require.Equal(t, map[string]string{req: "agent-a", ans.EventID: "user-1"}, j.LocalWrites, "both events were written on this replica")
	require.Equal(t, []sqlite.DecisionAckRow{{By: "user-1", Kind: "closed", At: at}}, j.Acks)
	require.False(t, j.TicketMissing)
	require.False(t, j.Rebuilding)
	require.Empty(t, j.Deletes)

	require.NoError(t, s.DeleteNode(t.Context(), "MTIX-1", false, "agent-a"))
	j, err = s.LoadDecisionJournal(t.Context(), req)
	require.NoError(t, err)
	require.True(t, j.TicketMissing, "the ticket row is gone")
	require.NotEmpty(t, j.Deletes, "the held delete names the request's ticket")

	_, err = s.LoadDecisionJournal(t.Context(), "no-such-id")
	require.ErrorIs(t, err, model.ErrNotFound)
}

// TestDecisionIndexQueries_FilterByKeyAddresseeAskerCategoryAndTime covers the
// index reads behind re-ask, list and the raise rate limit.
func TestDecisionIndexQueries_FilterByKeyAddresseeAskerCategoryAndTime(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	a := raiseDecisionAs(t, s, "MTIX-1", "alice", "bob", "ka", "gate")
	b := raiseDecisionAs(t, s, "MTIX-1", "alice", "carol", "kb", "info")
	c := raiseDecisionAs(t, s, "MTIX-1", "dave", "bob", "ka", "gate")

	ids, err := s.DecisionIDsByKey(t.Context(), "alice", "ka")
	require.NoError(t, err)
	require.Equal(t, []string{a}, ids, "the key is scoped to its asker")

	list := func(addressee, asker, category string) []string {
		got, lerr := s.ListDecisionRequestIDs(t.Context(), addressee, asker, category)
		require.NoError(t, lerr)
		return got
	}
	require.ElementsMatch(t, []string{a, b, c}, list("", "", ""))
	require.ElementsMatch(t, []string{a, c}, list("bob", "", ""))
	require.ElementsMatch(t, []string{a, b}, list("", "alice", ""))
	require.ElementsMatch(t, []string{b}, list("", "", "info"))
	require.ElementsMatch(t, []string{a}, list("bob", "alice", "gate"))
	require.Empty(t, list("nobody", "", ""))

	count := func(asker string, since time.Time) int {
		n, cerr := s.CountDecisionRequestsSince(t.Context(), asker, since)
		require.NoError(t, cerr)
		return n
	}
	var low, high string
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT min(raised_at),max(raised_at) FROM decision_index").Scan(&low, &high))
	start, err := time.Parse(time.RFC3339Nano, low)
	require.NoError(t, err)
	end, err := time.Parse(time.RFC3339Nano, high)
	require.NoError(t, err)
	require.Equal(t, 2, count("alice", start))
	require.Equal(t, 1, count("dave", start))
	require.Equal(t, 0, count("alice", end.Add(time.Second)), "a request raised before the window does not count")
	require.Equal(t, 0, count("nobody", start))
}
