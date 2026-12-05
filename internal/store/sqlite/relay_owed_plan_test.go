// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
)

// DOCUMENTED ABSENCE (compile-red on main; build tag redfirst_37_2 keeps the
// rest of the package compiling, and the loop drops the tag once the query
// exists): main has no relay order query. The constant-returning function
// relayOrderSubjectsQuery is this file's proposal for the statement
// RelayOrderSubjects runs, in the shape of unloggedLinesQuery.

// TestRelayOrderSubjects_ExplainQueryPlan_SearchesIndexes is design r3 T9
// (SQL Rule 1b: EXPLAIN QUERY PLAN of the package's own constant statement,
// in a test, arguments still bound). The query that finds, per journal event,
// the topmost task on its lines without an in-order creation reads the
// journal by index: a creation by the uid index or the primary key, never by
// idx_sync_events_op_type (every creation, per task) and never by a scan of
// sync_events or nodes.
func TestRelayOrderSubjects_ExplainQueryPlan_SearchesIndexes(t *testing.T) {
	t.Parallel()
	s := newInternalTestStore(t)
	plan := queryPlan(t, s, relayOrderSubjectsQuery())
	assertSearchesIndex(t, plan, "c", "idx_sync_events_uid")
	scan := regexp.MustCompile(`^SCAN (?:sync_events|c|n|nodes)\b`)
	for _, line := range plan {
		assert.NotContains(t, line, "idx_sync_events_op_type", "plan %q", plan)
		assert.False(t, scan.MatchString(line), "scans a table: %q in plan %q", line, plan)
	}
}
