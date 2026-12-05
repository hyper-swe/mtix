// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestRelayRootTasks_ExplainQueryPlan_SearchesTheJournalRangeAndTheUidIndex is
// SQL Rule 1b: the plan of the package's own constant statement, in a test,
// arguments still bound. The creations come from the primary key range of
// sync_events, never idx_sync_events_op_type (every creation, whatever the
// range), and each task is found by idx_nodes_uid, one probe per creation;
// neither table is scanned.
func TestRelayRootTasks_ExplainQueryPlan_SearchesTheJournalRangeAndTheUidIndex(t *testing.T) {
	t.Parallel()
	s := newInternalTestStore(t)
	plan := queryPlan(t, s, relayRootTasksQuery)
	assertSearchesIndex(t, plan, "n", "idx_nodes_uid")
	scan := regexp.MustCompile(`^SCAN (?:sync_events|e|n|nodes)\b`)
	for _, line := range plan {
		assert.NotContains(t, line, "idx_sync_events_op_type", "plan %q", plan)
		assert.False(t, scan.MatchString(line), "scans a table: %q in plan %q", line, plan)
	}
	assert.Contains(t, strings.Join(plan, "\n"), "SEARCH e USING INTEGER PRIMARY KEY",
		"the range is read by rowid: %q", plan)
}
