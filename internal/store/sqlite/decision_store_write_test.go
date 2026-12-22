// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

func requestJSON(t *testing.T, ticket model.DecisionTicket, key string) []byte {
	t.Helper()
	raw, err := json.Marshal(model.DecisionPayload{
		DecisionHeader:  model.DecisionHeader{V: 1, Kind: "request", RequestKey: key},
		DecisionRequest: &model.DecisionRequest{Question: "Proceed?", Ticket: ticket, Asker: model.DecisionActor{Kind: "agent"}, AnswerableBy: "user", RequiresOutcome: true},
	})
	require.NoError(t, err)
	return raw
}

func answerJSON(t *testing.T, target, key string) []byte {
	t.Helper()
	raw, err := json.Marshal(model.DecisionPayload{
		DecisionHeader: model.DecisionHeader{V: 1, Kind: "answer", RequestKey: key}, Target: target,
		DecisionAnswer: &model.DecisionAnswer{Note: "go", Decider: model.DecisionActor{Kind: "user"}, Channel: "cli-tty"},
	})
	require.NoError(t, err)
	return raw
}

func raiseDecision(t *testing.T, s *sqlite.Store, ticketID, key string) string {
	t.Helper()
	res, err := s.WriteDecisionComment(t.Context(), sqlite.DecisionCommentWrite{
		TicketID: ticketID, Author: "alice", To: "bob",
		Build: func(b sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			return sqlite.DecisionCommentBuilt{Payload: requestJSON(t, b.Ticket, key), Body: "Decision?"}, nil
		},
	})
	require.NoError(t, err)
	return res.EventID
}

// TestWriteDecisionComment_RaiseBuild_SeesTheHeldDeletesOfTheTicketChain pins
// the data the service needs to refuse a raise on a deleted ticket (ADR-008
// section 3.5): the build callback receives the journal deletes that name the
// ticket or a cascading ancestor, and none for a live ticket.
func TestWriteDecisionComment_RaiseBuild_SeesTheHeldDeletesOfTheTicketChain(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	mustCreateNode(t, s, "MTIX-1.1", "")
	mustCreateNode(t, s, "MTIX-2", "")
	stop := errors.New("stop after the snapshot")
	seen := func(ticketID string) []sqlite.DecisionDeleteFact {
		var got []sqlite.DecisionDeleteFact
		_, err := s.WriteDecisionComment(t.Context(), sqlite.DecisionCommentWrite{TicketID: ticketID, Author: "alice", To: "bob",
			Build: func(b sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
				got = b.Deletes
				return sqlite.DecisionCommentBuilt{}, stop
			}})
		require.ErrorIs(t, err, stop, "a build error aborts the write unchanged")
		return got
	}
	require.Empty(t, seen("MTIX-1.1"), "a live ticket has no held deletes")

	require.NoError(t, s.DeleteNode(t.Context(), "MTIX-1", true, "alice"))
	var rootUID string
	require.NoError(t, db.QueryRow("SELECT uid FROM nodes WHERE id='MTIX-1'").Scan(&rootUID))
	got := seen("MTIX-1.1")
	require.NotEmpty(t, got, "the cascading delete of the ancestor is held")
	var cascading bool
	for _, d := range got {
		cascading = cascading || (d.UID == rootUID && d.Cascade)
	}
	require.True(t, cascading, "the ancestor's delete carries its uid and cascade flag: %+v", got)
	require.Empty(t, seen("MTIX-2"), "an unrelated ticket is not affected")
}

// TestFindDecisionEventsByKey_ReturnsTheRequestEachEventBelongsTo pins the
// field the write-path request_key lookup compares (ADR-008 section 4.5).
func TestFindDecisionEventsByKey_ReturnsTheRequestEachEventBelongsTo(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	req := raiseDecision(t, s, "MTIX-1", "rk")
	ans, err := s.WriteDecisionComment(t.Context(), sqlite.DecisionCommentWrite{Target: req, Author: "bob", To: "alice", AckAgent: "bob", AckEvent: req,
		Build: func(sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			return sqlite.DecisionCommentBuilt{Payload: answerJSON(t, req, "ak"), Body: "Answer"}, nil
		}})
	require.NoError(t, err)

	rows, err := s.FindDecisionEventsByKey(t.Context(), "alice", "rk")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, sqlite.DecisionKeyRow{EventID: req, Kind: "request", PayloadSHA256: rows[0].PayloadSHA256, DecisionID: req}, rows[0])
	rows, err = s.FindDecisionEventsByKey(t.Context(), "bob", "ak")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, ans.EventID, rows[0].EventID)
	require.Equal(t, req, rows[0].DecisionID, "an answer belongs to its target request")
	none, err := s.FindDecisionEventsByKey(t.Context(), "bob", "missing")
	require.NoError(t, err)
	require.Empty(t, none)
}

// TestWriteDecisionComment_Errors_ReportTheCause covers the write refusals the
// service maps to codes: an unknown target and an identity-of-content no-op.
func TestWriteDecisionComment_Errors_ReportTheCause(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	_, err := s.WriteDecisionComment(t.Context(), sqlite.DecisionCommentWrite{Target: "no-such-event", Author: "bob", To: "alice",
		Build: func(sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			return sqlite.DecisionCommentBuilt{Payload: []byte("{}"), Body: "x"}, nil
		}})
	require.ErrorIs(t, err, model.ErrNotFound)

	req := raiseDecision(t, s, "MTIX-1", "rk")
	res, err := s.WriteDecisionComment(t.Context(), sqlite.DecisionCommentWrite{TicketID: "MTIX-1", Author: "alice", To: "bob",
		Build: func(sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			return sqlite.DecisionCommentBuilt{Existing: req}, nil
		}})
	require.NoError(t, err)
	require.Equal(t, sqlite.DecisionCommentResult{EventID: req, Existing: true}, res)
	_, err = s.WriteDecisionComment(t.Context(), sqlite.DecisionCommentWrite{TicketID: "MTIX-404", Author: "alice", To: "bob",
		Build: func(sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			return sqlite.DecisionCommentBuilt{}, nil
		}})
	require.ErrorIs(t, err, model.ErrNotFound)
}

// TestRecordDecisionAck_LatestTimeWins pins the local ack upsert (ADR-008 5.5).
func TestRecordDecisionAck_LatestTimeWins(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	req := raiseDecisionAs(t, s, "MTIX-1", "agent-a", "user-1", "rk", "")
	first := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	second := first.Add(time.Hour)
	require.NoError(t, s.RecordDecisionAck(t.Context(), req, "user-1", "set_aside", first, nil))
	require.NoError(t, s.RecordDecisionAck(t.Context(), req, "user-1", "set_aside", second, nil))
	j, err := s.LoadDecisionJournal(t.Context(), req)
	require.NoError(t, err)
	require.Len(t, j.Acks, 1)
	require.Equal(t, "set_aside", j.Acks[0].Kind)
	require.True(t, second.Equal(j.Acks[0].At), "the later ack replaces the earlier one: %v", j.Acks[0].At)
}
