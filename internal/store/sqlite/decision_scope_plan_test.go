// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The scope load of one decision card (MTIX-219.41) searches indexes and never
// scans the journal or the decision tables: the request by primary key, the
// asker's requests by decision_asker_key, the events that target them by
// decision_target, and the deletes by the op_type index, as the chain query
// before it (CLAUDE.md Rule 1b: EXPLAIN QUERY PLAN on the package's own
// constant SQL, arguments bound).
func TestDecisionScopeQueries_UseIndexes(t *testing.T) {
	s, err := New(t.TempDir(), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })

	for name, q := range map[string]string{
		"scope events":  decisionScopeEventsSQL,
		"scope deletes": decisionScopeDeletesSQL,
		"chain deletes": decisionChainDeletesSQL,
	} {
		plan := planOf(t, s, q, "some-event-id")
		for _, line := range strings.Split(plan, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "SCAN ") && !strings.Contains(line, "VIRTUAL TABLE") && !strings.Contains(line, "CONSTANT ROW") {
				t.Errorf("%s scans a table: %q\nplan:\n%s", name, line, plan)
			}
		}
	}
	events := planOf(t, s, decisionScopeEventsSQL, "some-event-id")
	assert.Contains(t, events, "decision_asker_key", "the asker's requests are found by the (asker, key) index")
	assert.Contains(t, events, "decision_target", "the events that target a scope request are found by decision_target")
	assert.Contains(t, planOf(t, s, decisionScopeDeletesSQL, "some-event-id"), "idx_sync_events_op_type")
}
