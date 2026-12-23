// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// Replaces the rule "219.5 S2: open never writes" for an installed index that
// is behind (ADR-008 section 3.3). A diagnose-only open keeps every byte. An
// ordinary writable open changes the index tables only, and only when the index
// is behind.
func TestDecisionProjection_StaleIndex_WhichOpenWrites(t *testing.T) {
	s, path := newDurabilityTestStore(t)
	require.NoError(t, s.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
	seedCountEvent(t, s, 1, "comment", decisionComment)
	require.NoError(t, s.Close())
	sum := func() [32]byte {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		return sha256.Sum256(data)
	}

	before := sum()
	diagnosed, err := NewForDiagnosis(path, s.logger, nil)
	require.NoError(t, err)
	stale, err := diagnosed.DecisionIndexStale(t.Context())
	require.NoError(t, err)
	require.True(t, stale)
	require.ErrorContains(t, diagnosed.CheckDecisionRead(t.Context()), "decision index is stale")
	require.NoError(t, diagnosed.Close())
	require.Equal(t, before, sum(), "a diagnose-only open keeps every byte")

	others := nonIndexRows(t, path)
	opened, err := New(path, s.logger)
	require.NoError(t, err)
	stale, err = opened.DecisionIndexStale(t.Context())
	require.NoError(t, err)
	require.False(t, stale)
	require.NoError(t, opened.Close())
	require.Equal(t, others, nonIndexRows(t, path), "only the index tables change")
	require.NotEqual(t, before, sum())

	current := sum()
	again, err := New(path, s.logger)
	require.NoError(t, err)
	require.NoError(t, again.Close())
	require.Equal(t, current, sum(), "a current index: no byte changes")
}

// nonIndexRows is every row of every table outside the decision index.
func nonIndexRows(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	collect := func(query string) []string {
		rows, err := db.QueryContext(t.Context(), query)
		require.NoError(t, err)
		defer func() { require.NoError(t, rows.Close()) }()
		cols, err := rows.Columns()
		require.NoError(t, err)
		var out []string
		for rows.Next() {
			values := make([]any, len(cols))
			targets := make([]any, len(cols))
			for i := range values {
				targets[i] = &values[i]
			}
			require.NoError(t, rows.Scan(targets...))
			out = append(out, fmt.Sprint(values...))
		}
		require.NoError(t, rows.Err())
		slices.Sort(out)
		return out
	}
	var all []string
	for _, table := range collect(`SELECT name FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'decision\_%' ESCAPE '\'`) {
		name := table
		for _, row := range collect(`SELECT * FROM "` + name + `"`) {
			all = append(all, name+": "+row)
		}
	}
	require.NotEmpty(t, all)
	return all
}
