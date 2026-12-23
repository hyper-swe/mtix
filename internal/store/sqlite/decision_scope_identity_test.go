// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// raiseUnrelatedSameKey writes a request by alice under key "a" on ticketID
// that names nothing in its supersedes: same scope, no supersedes link.
func raiseUnrelatedSameKey(t *testing.T, s *sqlite.Store, ticketID string) string {
	t.Helper()
	res, err := s.WriteDecisionComment(t.Context(), sqlite.DecisionCommentWrite{
		TicketID: ticketID, Author: "alice", To: "bob",
		Build: func(b sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			raw, merr := json.Marshal(model.DecisionPayload{
				DecisionHeader: model.DecisionHeader{V: 1, Kind: "request", RequestKey: "rk-unrelated"},
				DecisionRequest: &model.DecisionRequest{Question: "Proceed elsewhere?", Key: "a", Category: "gate", Ticket: b.Ticket,
					Asker: model.DecisionActor{Kind: "agent"}, AnswerableBy: "user", RequiresOutcome: true},
			})
			return sqlite.DecisionCommentBuilt{Payload: raw, Body: "Decision?"}, merr
		},
	})
	require.NoError(t, err)
	return res.EventID
}

// shown is what the card shows from the journal: the events, the deletes and
// the first-seen time of the earliest delete.
func shown(t *testing.T, j sqlite.DecisionJournal) []byte {
	t.Helper()
	b, err := json.Marshal(struct {
		Events     []sqlite.DecisionJournalEvent
		Deletes    []sqlite.DecisionDeleteFact
		DeleteSeen any
	}{j.Events, j.Deletes, j.DeleteSeen})
	require.NoError(t, err)
	return b
}

// MTIX-219.41: loading the rest of the scope for the fold leaves what the card
// shows byte for byte as it was. The fixture is the superseder-delete one
// (a request, a re-ask that supersedes it, the re-ask's ticket deleted); a
// same-key request with no supersedes link and a deleted ticket of its own is
// then added. Its request and delete reach the fold through Scope and
// ScopeDeletes only.
func TestLoadDecisionJournal_ScopeMembers_LeaveShownEventsAndDeleteSeenByteIdentical(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	for _, id := range []string{"MTIX-1", "MTIX-2", "MTIX-3"} {
		mustCreateNode(t, s, id, "")
	}
	first := raiseDecisionAs(t, s, "MTIX-1", "alice", "bob", "a", "gate")
	reask := raiseSuperseding(t, s, "MTIX-2", first)
	require.NoError(t, s.DeleteNode(t.Context(), "MTIX-2", false, "alice"))
	before, err := s.LoadDecisionJournal(t.Context(), first)
	require.NoError(t, err)
	require.NotEmpty(t, before.Deletes)
	require.NotNil(t, before.DeleteSeen)

	other := raiseUnrelatedSameKey(t, s, "MTIX-3")
	require.NoError(t, s.DeleteNode(t.Context(), "MTIX-3", false, "alice"))
	after, err := s.LoadDecisionJournal(t.Context(), first)
	require.NoError(t, err)

	assert.Equal(t, string(shown(t, before)), string(shown(t, after)), "the shown events, deletes and delete time are unchanged")
	var scope []string
	for _, e := range after.Scope {
		scope = append(scope, e.EventID)
	}
	assert.Contains(t, scope, other, "the unrelated same-key request reaches the fold")
	assert.NotContains(t, scope, reask, "an event already shown is not repeated")
	assert.NotContains(t, scope, first)
	var uid string
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT ref_uid FROM decision_ticket_refs WHERE decision_id=? AND idx=0", other).Scan(&uid))
	require.NotEmpty(t, uid)
	var deleted []string
	for _, d := range after.ScopeDeletes {
		deleted = append(deleted, d.UID)
	}
	assert.Contains(t, deleted, uid)
}

// A request of another asker is outside the scope, so its supersedes is ignored
// (ADR-008 section 3.4 rule 4). The delete of its ticket must not be shown on
// the request it names, nor set the time that request was seen as deleted.
func TestLoadDecisionJournal_SupersederOfAnotherAsker_ItsTicketDeleteIsNotShown(t *testing.T) {
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	mustCreateNode(t, s, "MTIX-2", "")
	first := raiseDecisionAs(t, s, "MTIX-1", "alice", "bob", "a", "gate")
	_, err := s.WriteDecisionComment(t.Context(), sqlite.DecisionCommentWrite{
		TicketID: "MTIX-2", Author: "carol", To: "bob",
		Build: func(b sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			raw, merr := json.Marshal(model.DecisionPayload{
				DecisionHeader: model.DecisionHeader{V: 1, Kind: "request", RequestKey: "rk-carol"},
				DecisionRequest: &model.DecisionRequest{Question: "Proceed instead?", Key: "a", Category: "gate", Ticket: b.Ticket,
					Asker: model.DecisionActor{Kind: "agent"}, AnswerableBy: "user", RequiresOutcome: true, Supersedes: []string{first}},
			})
			return sqlite.DecisionCommentBuilt{Payload: raw, Body: "Decision?"}, merr
		},
	})
	require.NoError(t, err)
	require.NoError(t, s.DeleteNode(t.Context(), "MTIX-2", false, "carol"))

	j, err := s.LoadDecisionJournal(t.Context(), first)

	require.NoError(t, err)
	assert.Empty(t, j.Deletes)
	assert.Nil(t, j.DeleteSeen)
}

func TestScopeUsesDecodedMembers(t *testing.T) {
	for _, tc := range []struct{ name, key, needle, insert string }{
		{"key", "a", `"key":`, `"key":"other",`},
		{"ticket", "", `"ticket":`, `"ticket":{"uid":"other"},`},
		{"uid", "", `"ticket":{`, `"uid":"other",`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db := mutationTestStore(t)
			sqlite.SeedDecisionDeleteTestMachineHash(t, db)
			mustCreateNode(t, s, "MTIX-1", "")
			first := raiseDecisionAs(t, s, "MTIX-1", "alice", "bob", tc.key, "one")
			other := raiseDecisionAs(t, s, "MTIX-1", "alice", "bob", tc.key, "two")
			var raw string
			require.NoError(t, db.QueryRowContext(t.Context(), "SELECT payload FROM sync_events WHERE event_id=?", other).Scan(&raw))
			require.Equal(t, 1, strings.Count(raw, tc.needle))
			replacement := tc.insert + tc.needle
			if tc.name == "uid" {
				replacement = tc.needle + tc.insert
			}
			for _, body := range []string{strings.Replace(raw, tc.needle, replacement, 1), raw} {
				_, err := db.ExecContext(t.Context(), "UPDATE sync_events SET payload=? WHERE event_id=?", body, other)
				require.NoError(t, err)
				require.NoError(t, s.ReindexDecisions(t.Context()))
				for _, pair := range [][2]string{{first, other}, {other, first}} {
					j, err := s.LoadDecisionJournal(t.Context(), pair[0])
					require.NoError(t, err)
					require.Len(t, j.Scope, 1)
					require.Equal(t, pair[1], j.Scope[0].EventID)
				}
			}
		})
	}
}
