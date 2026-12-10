// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"encoding/json"
	"testing"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// raiseSuperseding writes a re-ask on ticketID that names first in its supersedes.
func raiseSuperseding(t *testing.T, s *sqlite.Store, ticketID, first string) string {
	t.Helper()
	res, err := s.WriteDecisionComment(t.Context(), sqlite.DecisionCommentWrite{
		TicketID: ticketID, Author: "alice", To: "bob",
		Build: func(b sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			raw, merr := json.Marshal(model.DecisionPayload{
				DecisionHeader: model.DecisionHeader{V: 1, Kind: "request", RequestKey: "rk-reask"},
				DecisionRequest: &model.DecisionRequest{Question: "Proceed again?", Key: "a", Category: "gate", Ticket: b.Ticket,
					Asker: model.DecisionActor{Kind: "agent"}, AnswerableBy: "user", RequiresOutcome: true, Supersedes: []string{first}},
			})
			return sqlite.DecisionCommentBuilt{Payload: raw, Body: "Decision?"}, merr
		},
	})
	require.NoError(t, err)
	return res.EventID
}

// TestLoadDecisionJournal_SupersederDelete_IsLoadedByUidAloneAndByPathAlone pins
// both branches of the superseder part of readDecisionDeletes (ADR-008 section
// 3.4 rules 1 and 4). The first request is on a live ticket, so only a delete of
// the re-ask's ticket can appear. Each row leaves exactly one way to match it, so
// dropping either branch fails a row (mtix-5 S3, 219.8 r2).
func TestLoadDecisionJournal_SupersederDelete_IsLoadedByUidAloneAndByPathAlone(t *testing.T) {
	rows := []struct {
		name  string
		setup string // SQL that removes one of the two ways to match the delete
	}{
		{"both_intact", ``},
		{"uid_only", `UPDATE sync_events SET node_id = 'RENAMED-2', payload = json_remove(payload, '$.path') WHERE op_type = 'delete' AND uid <> ''`},
		{"path_only", `UPDATE sync_events SET uid = NULL WHERE op_type = 'delete'`},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			s, db := mutationTestStore(t)
			sqlite.SeedDecisionDeleteTestMachineHash(t, db)
			mustCreateNode(t, s, "MTIX-1", "")
			mustCreateNode(t, s, "MTIX-2", "")
			first := raiseDecisionAs(t, s, "MTIX-1", "alice", "bob", "a", "gate")
			raiseSuperseding(t, s, "MTIX-2", first)
			require.NoError(t, s.DeleteNode(t.Context(), "MTIX-2", false, "alice"))
			if tc.setup != "" {
				res, err := db.ExecContext(t.Context(), tc.setup)
				require.NoError(t, err)
				n, err := res.RowsAffected()
				require.NoError(t, err)
				require.Positive(t, n, "the row's setup changed a delete event")
			}

			j, err := s.LoadDecisionJournal(t.Context(), first)
			require.NoError(t, err)
			require.NotEmpty(t, j.Deletes, "the delete of the re-ask's ticket reaches the fold of the first request")
		})
	}
}
