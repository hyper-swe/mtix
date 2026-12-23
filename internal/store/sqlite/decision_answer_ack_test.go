// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

func TestWriteDecisionComment_ListedAnswerer_OnlyAddresseeAcknowledges(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	ctx := t.Context()
	req, err := s.WriteDecisionComment(ctx, sqlite.DecisionCommentWrite{TicketID: "MTIX-1", Author: "alice", To: "bob",
		Build: func(b sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			raw, err := json.Marshal(model.DecisionPayload{DecisionHeader: model.DecisionHeader{V: 1, Kind: "request", RequestKey: "ask"},
				DecisionRequest: &model.DecisionRequest{Ticket: b.Ticket, Question: "Proceed?", Asker: model.DecisionActor{Kind: "agent"}, AnswerableBy: "user", Answerers: []string{"carol"}, RequiresOutcome: true}})
			return sqlite.DecisionCommentBuilt{Payload: raw, Body: "Decision?"}, err
		}})
	require.NoError(t, err)
	for _, author := range []string{"carol", "bob"} {
		res, err := s.WriteDecisionComment(ctx, sqlite.DecisionCommentWrite{Target: req.EventID, RequestSHA256: provenDigest(t, s, req.EventID), Author: author, To: "alice", AckAgent: author, AckEvent: req.EventID,
			Build: func(sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
				return sqlite.DecisionCommentBuilt{Payload: answerJSON(t, req.EventID, "answer-"+author), Body: "Answer"}, nil
			}})
		require.NoError(t, err)
		require.NotEmpty(t, res.EventID)
		for _, agent := range []string{"bob", "carol"} {
			var ack bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_inbox_ack WHERE agent_id=? AND event_seq=(SELECT rowid FROM sync_events WHERE event_id=?))`, agent, req.EventID).Scan(&ack))
			require.Equal(t, author == "bob" && agent == "bob", ack, "after %s, inbox %s", author, agent)
		}
	}
}
