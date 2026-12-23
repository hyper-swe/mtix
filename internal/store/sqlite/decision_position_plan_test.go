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

// Both cursor statements of the decision history (MTIX-219.68) run once per
// page, so they search the journal and never read all of it (CLAUDE.md Rule
// 1b: EXPLAIN QUERY PLAN on the package's own constant SQL, arguments bound).
func TestDecisionPositionQueries_SearchByRowNumber(t *testing.T) {
	s, err := New(t.TempDir(), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })

	for name, plan := range map[string]string{
		"position": planOf(t, s, decisionPositionSQL),
		"holds":    planOf(t, s, holdsDecisionPositionSQL, 1, "some-event-id"),
	} {
		assert.Contains(t, plan, "SEARCH sync_events USING", name)
		assert.NotContains(t, plan, "SCAN sync_events", name)
		assert.False(t, strings.Contains(plan, "TEMP B-TREE"), "%s sorts: %s", name, plan)
	}
	assert.Contains(t, planOf(t, s, decisionRewriteStampSQL, decisionProjectorVersion), "SEARCH decision_index_meta USING INTEGER PRIMARY KEY")
}
