// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// ADR-008 §3.3 budgets at 100k events and 10k decision rows (MTIX-219.12).
const (
	perfReindexBudget  = 10 * time.Second
	perfAntiJoinBudget = 50 * time.Millisecond
)

// TestDecisionPerfGate runs the live budgets on one bulk fixture. It is slow
// (a 100k-event board), so it runs only with MTIX_PERF_GATE=1, in its own CI
// step. Each measure has a deadline well past its budget, so a quadratic
// regression fails instead of hanging.
func TestDecisionPerfGate(t *testing.T) {
	if os.Getenv("MTIX_PERF_GATE") != "1" {
		t.Skip("set MTIX_PERF_GATE=1 to run the ADR-008 §3.3 performance budgets")
	}
	s := perfFixtureBoard(t, filepath.Join(t.TempDir(), "gate.db"))

	requirePerfCounts(t, s)

	t.Run("PairedApply", func(t *testing.T) { pairedDecisionGate(t, s) })

	t.Run("Reindex", func(t *testing.T) {
		var took []time.Duration
		for range 3 {
			result, markErr := s.WriteDB().ExecContext(t.Context(), "UPDATE decision_index_meta SET rebuilt_at='marker' WHERE id=1")
			require.NoError(t, markErr)
			n, markErr := result.RowsAffected()
			require.NoError(t, markErr)
			require.Equal(t, int64(1), n)
			ctx, cancel := context.WithTimeout(t.Context(), 6*perfReindexBudget)
			start := time.Now()
			err := s.ReindexDecisions(ctx)
			took = append(took, time.Since(start))
			late := ctx.Err() != nil
			cancel()
			// A run that reaches the deadline is over budget: fail on the budget, not on the cancel error.
			require.False(t, late, "reindex of 100k events must take under 10 s (ADR-008 §3.3): run stopped at the %s deadline (%v)", 6*perfReindexBudget, err)
			require.NoError(t, err)
			var rebuilt string
			require.NoError(t, s.WriteDB().QueryRowContext(t.Context(), "SELECT rebuilt_at FROM decision_index_meta WHERE id=1").Scan(&rebuilt))
			require.NotEmpty(t, rebuilt)
			require.NotEqual(t, "marker", rebuilt)
			requirePerfCounts(t, s)
		}
		t.Logf("PERF reindex_median_ms=%.0f max_ms=%.0f budget_ms=%.0f", ms(perfMedian(took)), ms(perfMax(took)), ms(perfReindexBudget))
		require.Less(t, perfMedian(took), perfReindexBudget, "reindex of 100k events must take under 10 s (ADR-008 §3.3)")
	})

	t.Run("IdentityAntiJoin", func(t *testing.T) {
		var took []time.Duration
		for range 7 {
			ctx, cancel := context.WithTimeout(t.Context(), 200*perfAntiJoinBudget)
			start := time.Now()
			err := sqlite.InspectDecisionJournalForTest(ctx, s)
			took = append(took, time.Since(start))
			cancel()
			require.NoError(t, err)
		}
		t.Logf("PERF antijoin_median_ms=%.2f max_ms=%.2f budget_ms=%.0f", ms(perfMedian(took)), ms(perfMax(took)), ms(perfAntiJoinBudget))
		require.Less(t, perfMedian(took), perfAntiJoinBudget, "the journal identity check must take under 50 ms at 10k decision rows (ADR-008 §3.3)")
	})
	t.Run("TicketReferences", func(t *testing.T) { decisionReferenceGate(t, s) })
}

func requirePerfCounts(t *testing.T, s *sqlite.Store) {
	t.Helper()
	var events, decisions, cards int
	require.NoError(t, s.WriteDB().QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM sync_events),
(SELECT count(*) FROM decision_events),(SELECT count(*) FROM decision_index)`).Scan(&events, &decisions, &cards))
	require.Equal(t, perfTickets+2*perfDecisions, events)
	require.Equal(t, 2*perfDecisions, decisions)
	require.Equal(t, perfDecisions, cards)
}
