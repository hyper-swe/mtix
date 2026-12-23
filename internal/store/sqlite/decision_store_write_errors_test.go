// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// A decision write is one transaction: every failing step (the target lookup,
// the ticket snapshot, the annotation, the journal event) must abort it with a
// wrapped cause, and a write the store cannot place must say so.
func TestWriteDecisionComment_DamagedState_FailsWrappedAndStoresNothing(t *testing.T) {
	cases := []struct {
		name   string
		damage []string
		raise  bool // raise on the ticket instead of answering the request
		want   string
		is     error
	}{
		{"target-lookup", []string{"ALTER TABLE sync_events RENAME TO sync_events_gone"}, false, "resolve decision ticket", nil},
		{"ticket-snapshot", []string{"ALTER TABLE sync_events RENAME TO sync_events_gone"}, true, "query held decision deletes", nil},
		{"request-ack", []string{"DROP TABLE agent_inbox_ack"}, false, "record selective inbox acknowledgement", nil},
		{"annotations-undecodable", []string{"UPDATE nodes SET annotations = '{broken' WHERE id = 'MTIX-1'"}, false, "decode annotations for MTIX-1", nil},
		{"annotations-column", []string{"ALTER TABLE nodes RENAME COLUMN annotations TO annotations_gone"}, false, "annotations", nil},
		{"annotations-write", []string{"CREATE TRIGGER fail_annotations BEFORE UPDATE OF annotations ON nodes BEGIN SELECT RAISE(ABORT, 'injected annotation failure'); END"}, false, "set annotations for MTIX-1", nil},
		{"journal-event", []string{"CREATE TRIGGER fail_journal BEFORE INSERT ON sync_events BEGIN SELECT RAISE(ABORT, 'injected journal failure'); END"}, false, "injected journal failure", nil},
		{"ticket-deleted-row", []string{"UPDATE nodes SET deleted_at = '2026-12-01T00:00:00Z' WHERE id = 'MTIX-1'"}, false, "", model.ErrNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDecisionDamageFixture(t)
			digest := provenDigest(t, f.s, f.req)
			f.damage(t, tc.damage...)
			var before int
			require.NoError(t, f.db.QueryRowContext(t.Context(), "SELECT count(*) FROM decision_events").Scan(&before))

			w := sqlite.DecisionCommentWrite{Target: f.req, RequestSHA256: digest, Author: "bob", To: "alice", AckAgent: "bob", AckEvent: f.req,
				Build: func(sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
					return sqlite.DecisionCommentBuilt{Payload: answerJSON(t, f.req, "ak2"), Body: "Another"}, nil
				}}
			if tc.raise {
				w = sqlite.DecisionCommentWrite{TicketID: "MTIX-1", Author: "alice", To: "bob",
					Build: func(b sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
						return sqlite.DecisionCommentBuilt{Payload: requestJSON(t, b.Ticket, "rk2"), Body: "Again?"}, nil
					}}
			}
			_, err := f.s.WriteDecisionComment(t.Context(), w)

			require.Error(t, err)
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
			}
			if tc.is != nil {
				require.ErrorIs(t, err, tc.is)
			}
			var after int
			require.NoError(t, f.db.QueryRowContext(t.Context(), "SELECT count(*) FROM decision_events").Scan(&after))
			require.Equal(t, before, after, "a refused write stores no journal event")
		})
	}
}

// An answer acknowledges the request in the answerer's own inbox only when the
// request was addressed to that agent; any other answerer writes without an ack.
func TestWriteDecisionComment_AckForAnotherAgent_WritesWithoutInboxAck(t *testing.T) {
	f := newDecisionDamageFixture(t)

	res, err := f.s.WriteDecisionComment(t.Context(), sqlite.DecisionCommentWrite{Target: f.req, RequestSHA256: provenDigest(t, f.s, f.req), Author: "carol", To: "alice", AckAgent: "carol", AckEvent: f.req,
		Build: func(sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			return sqlite.DecisionCommentBuilt{Payload: answerJSON(t, f.req, "ck"), Body: "Answer"}, nil
		}})

	require.NoError(t, err)
	require.NotEmpty(t, res.EventID)
	require.False(t, res.Existing)
}

func TestRecordDecisionAck_DamagedTable_ReturnsWrappedError(t *testing.T) {
	f := newDecisionDamageFixture(t)
	f.damage(t, "DROP TABLE decision_acks")

	err := f.s.RecordDecisionAck(t.Context(), f.req, "user-1", "closed", time.Now(), nil)

	require.ErrorContains(t, err, "record decision ack")
}
