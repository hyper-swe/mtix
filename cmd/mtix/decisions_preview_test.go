// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

// hideDecisionIndex leaves the journal intact, as on an upgrade or before a scan.
func hideDecisionIndex(t *testing.T, mode string) {
	t.Helper()
	query := `DELETE FROM decision_ticket_refs;
DELETE FROM decision_index;
DELETE FROM decision_events;
UPDATE decision_index_meta SET watermark_rowid=0, watermark_event_id=NULL;`
	if mode == "upgrade" {
		query = `DROP TRIGGER decision_delete_removed;
DROP TRIGGER decision_delete_changed;
DROP TRIGGER decision_comment_changed;
DROP TABLE decision_index_meta;
DROP TABLE decision_events;
DROP TABLE decision_index;
DROP TABLE decision_first_seen;
DROP TABLE decision_local_meta;
DROP TABLE decision_local_writes;
DROP TABLE decision_acks;
DROP TABLE decision_ticket_refs;`
	}
	// This writer performed the setup itself, so data_version did not
	// change. Discard its cached probe as a newly opened writer would.
	query += " DROP TABLE IF EXISTS temp.decision_checked;"
	_, err := app.store.WriteDB().ExecContext(t.Context(), query)
	require.NoError(t, err)
}

func TestDecisionCommandPreviewsCatchUp(t *testing.T) {
	for _, mode := range []string{"upgrade", "lag"} {
		for _, verb := range []string{"answer", "withdraw", "outcome", "ack-closed", "deleted"} {
			t.Run(mode+"/"+verb, func(t *testing.T) {
				decisionsFixture(t)
				id, _ := raiseOnTicket(t, "Proceed?")
				answer := []string{"answer", id, "--as", testFounder, "--option", "approve"}
				if verb == "outcome" {
					mustDecisions(t, "y\n", answer...)
				}
				if verb == "deleted" || verb == "ack-closed" {
					require.NoError(t, app.store.DeleteNode(t.Context(), "TEST-1", false, "admin"))
				}
				hideDecisionIndex(t, mode)
				mustDecisions(t, "", "list", "--as", testFounder)
				_, _, err := runDecisions(t, "", "show", id, "--as", testFounder)
				require.Equal(t, service.DecisionNotFound, service.DecisionErrorCode(err))
				switch verb {
				case "answer":
					mustDecisions(t, "y\n", answer...)
				case "withdraw":
					mustDecisions(t, "", verb, id, "--as", testAsker, "--reason-code", "other")
				case "outcome":
					mustDecisions(t, "", verb, id, "--as", testAsker, "--refused", "--text", "Tests failed")
				case "ack-closed":
					mustDecisions(t, "", verb, id, "--as", testFounder)
				case "deleted":
					_, _, err = runDecisions(t, "y\n", answer...)
					require.Equal(t, service.DecisionTicketDeletedCode, service.DecisionErrorCode(err))
				}
				require.Equal(t, id, showCard(t, id).ID)
			})
		}
	}
}
