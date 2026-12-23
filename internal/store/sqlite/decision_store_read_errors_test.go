// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// decisionDamageFixture is a store with one request (alice to bob) and bob's
// answer, plus a second connection that damages the schema the way a corrupt
// or older replica would.
type decisionDamageFixture struct {
	s        *sqlite.Store
	db       *sql.DB
	req, ans string
}

func newDecisionDamageFixture(t *testing.T) decisionDamageFixture {
	t.Helper()
	s, db := mutationTestStore(t)
	sqlite.SeedDecisionDeleteTestMachineHash(t, db)
	mustCreateNode(t, s, "MTIX-1", "")
	req := raiseDecision(t, s, "MTIX-1", "rk")
	ans, err := s.WriteDecisionComment(t.Context(), sqlite.DecisionCommentWrite{Target: req, RequestSHA256: provenDigest(t, s, req), Author: "bob", To: "alice", AckAgent: "bob", AckEvent: req,
		Build: func(sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			return sqlite.DecisionCommentBuilt{Payload: answerJSON(t, req, "ak"), Body: "Answer"}, nil
		}})
	require.NoError(t, err)
	return decisionDamageFixture{s: s, db: db, req: req, ans: ans.EventID}
}

func (f decisionDamageFixture) damage(t *testing.T, stmts ...string) {
	t.Helper()
	for _, stmt := range stmts {
		_, err := f.db.ExecContext(t.Context(), stmt)
		require.NoError(t, err, stmt)
	}
}

// Every decision read must surface a failing table or a malformed stored value
// wrapped with context, never fold a partial journal as if it were whole
// (ADR-008 section 3.3: a swallowed read error would hide a closure).
func TestDecisionStoreReads_DamagedState_SurfaceWrappedErrors(t *testing.T) {
	// A view in place of a table feeds NULL (unscannable) or an erroring value.
	const dropIndex = "DROP TABLE decision_index"
	cases := []struct {
		name   string
		damage []string
		op     func(t *testing.T, f decisionDamageFixture) error
		want   string
		is     error
	}{
		{"resolve-query", []string{dropIndex}, resolveRef, "resolve decision", nil},
		{"resolve-missing-schema", []string{dropIndex, "DROP TABLE decision_index_meta"}, resolveRef, "", model.ErrNotFound},
		{"resolve-scan", []string{dropIndex, "CREATE VIEW decision_index AS SELECT NULL AS decision_id, 'd-x' AS short_id"}, resolveRef, "scan decision id", nil},
		{"resolve-iterate", []string{dropIndex, "CREATE VIEW decision_index AS SELECT " + failOnSecondRow("'d-x'") + " AS decision_id, 'd-x' AS short_id FROM " + twoRows}, resolveRef, "resolve decision", nil},
		{"journal-events-query", []string{"DROP TABLE decision_events"}, loadJournal, "read decision events", nil},
		{"journal-deletes-query", []string{"DROP TABLE decision_ticket_refs"}, loadJournal, "read decision deletes", nil},
		{"journal-local-writes", []string{"DROP TABLE decision_local_writes"}, loadJournal, "read local write", nil},
		{"journal-first-seen", []string{"DROP TABLE decision_first_seen"}, loadJournal, "read first seen", nil},
		{"journal-first-seen-time", []string{"UPDATE decision_first_seen SET seen_at = 'not a time'"}, loadJournal, "parse decision time", nil},
		{"journal-baseline-query", []string{"DROP TABLE decision_local_meta"}, loadJournal, "read decision baseline", nil},
		{"journal-baseline-time", []string{"UPDATE decision_local_meta SET baseline_at = 'not a time'"}, loadJournal, "parse decision time", nil},
		{"journal-acks-query", []string{"DROP TABLE decision_acks"}, loadJournal, "read decision acks", nil},
		{"journal-acks-time", []string{"INSERT INTO decision_acks VALUES ('{req}', 'bob', 'closed', 'not a time')"}, loadJournal, "parse decision time", nil},
		{"journal-acks-scan", []string{"DROP TABLE decision_acks", "CREATE VIEW decision_acks AS SELECT decision_id, 'bob' AS by_author, 'closed' AS kind, NULL AS acked_at FROM decision_index"}, loadJournal, "scan decision ack", nil},
		{"journal-acks-iterate", []string{"DROP TABLE decision_acks", "CREATE VIEW decision_acks AS SELECT '{req}' AS decision_id, 'bob' AS by_author, 'closed' AS kind, " +
			failOnSecondRow("'2026-12-01T00:00:00Z'") + " AS acked_at FROM " + twoRows}, loadJournal, "read decision acks", nil},
		{"journal-deletes-first-seen", nil, loadDeletedJournal, "read first seen", nil},
		{"journal-skips-non-decision-comment", []string{"UPDATE sync_events SET payload = 'not json' WHERE event_id = '{ans}'", "DELETE FROM decision_first_seen"}, loadJournalExpectingOneEvent, "", nil},
		{"journal-ticket-query", []string{"ALTER TABLE nodes RENAME COLUMN deleted_at TO deleted_gone"}, loadJournal, "read decision ticket", nil},
		{"find-key-query", []string{"DROP TABLE decision_events"}, findByKey, "find decision by key", nil},
		{"find-key-missing-schema", []string{"DROP TABLE decision_events", "DROP TABLE decision_index_meta"}, findByKey, "", nil},
		{"find-key-scan", []string{"DROP TABLE decision_events", "CREATE VIEW decision_events AS SELECT NULL AS event_id, 'request' AS kind, 'x' AS payload_sha256, 'x' AS decision_id, 'alice' AS author, 'rk' AS request_key, 1 AS journal_rowid"}, findByKey, "scan decision key", nil},
		{"ids-by-key-query", []string{dropIndex}, idsByKey, "decisions by key", nil},
		{"ids-by-key-scan", []string{dropIndex, "CREATE VIEW decision_index AS SELECT NULL AS decision_id, 'alice' AS asker, 'ka' AS key"}, idsByKey, "scan decisions by key", nil},
		{"ids-by-key-missing-schema", []string{dropIndex, "DROP TABLE decision_index_meta"}, idsByKey, "", nil},
		{"list-query", []string{dropIndex}, listIDs, "list decisions", nil},
		{"list-missing-schema", []string{dropIndex, "DROP TABLE decision_index_meta"}, listIDs, "", nil},
		{"count-query", []string{dropIndex}, countSince, "count raised decisions", nil},
		{"count-missing-schema", []string{dropIndex, "DROP TABLE decision_index_meta"}, countSince, "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDecisionDamageFixture(t)
			stmts := make([]string, len(tc.damage))
			for i, d := range tc.damage {
				stmts[i] = strings.ReplaceAll(strings.ReplaceAll(d, "{req}", f.req), "{ans}", f.ans)
			}
			f.damage(t, stmts...)

			err := tc.op(t, f)

			if tc.want == "" && tc.is == nil {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
			}
			if tc.is != nil {
				require.ErrorIs(t, err, tc.is)
			}
		})
	}
}

// twoRows is a derived table of two rows; failOnSecondRow(v) is v on the first
// row and an integer-overflow error on the second, so a read fails after one
// row was scanned (the rows.Err path, not the query path).
const twoRows = "(SELECT 1 AS n UNION ALL SELECT 2)"

func failOnSecondRow(v string) string {
	return "CASE n WHEN 2 THEN abs(-9223372036854775807 - 1) ELSE " + v + " END"
}

// loadDeletedJournal loads the journal of a request whose ticket was deleted
// when the first-seen table is gone, so the held delete's first-seen read fails.
func loadDeletedJournal(t *testing.T, f decisionDamageFixture) error {
	require.NoError(t, f.s.DeleteNode(t.Context(), "MTIX-1", false, "alice"))
	f.damage(t, "DROP TABLE decision_first_seen")
	return loadJournal(t, f)
}

// loadJournalExpectingOneEvent pins that a stored comment without a decision
// member is skipped (the fold never sees it) and a missing first-seen row is
// simply absent from the journal.
func loadJournalExpectingOneEvent(t *testing.T, f decisionDamageFixture) error {
	j, err := f.s.LoadDecisionJournal(t.Context(), f.req)
	require.NoError(t, err)
	require.Len(t, j.Events, 1, "only the request remains a decision event")
	require.Empty(t, j.FirstSeen)
	return nil
}

func resolveRef(t *testing.T, f decisionDamageFixture) error {
	_, err := f.s.ResolveDecisionRef(t.Context(), "d-x")
	return err
}

func loadJournal(t *testing.T, f decisionDamageFixture) error {
	_, err := f.s.LoadDecisionJournal(t.Context(), f.req)
	return err
}

func findByKey(t *testing.T, f decisionDamageFixture) error {
	_, err := f.s.FindDecisionEventsByKey(t.Context(), "alice", "rk")
	return err
}

func idsByKey(t *testing.T, f decisionDamageFixture) error {
	_, err := f.s.DecisionIDsByKey(t.Context(), "alice", "ka")
	return err
}

func listIDs(t *testing.T, f decisionDamageFixture) error {
	_, err := f.s.ListDecisionRequestIDs(t.Context(), "", "", "")
	return err
}

func countSince(t *testing.T, f decisionDamageFixture) error {
	_, err := f.s.CountDecisionRequestsSince(t.Context(), "alice", time.Now().Add(-time.Hour))
	return err
}
