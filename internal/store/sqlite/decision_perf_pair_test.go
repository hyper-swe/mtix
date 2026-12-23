// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

func pairedDecisionGate(t *testing.T, src *sqlite.Store) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	const total = perfTickets + 2*perfDecisions
	require.Len(t, perfWriteEvents(t, src, path, total+1), total)
	for _, mode := range []string{"clone", "pull"} {
		t.Run(mode, func(t *testing.T) {
			var control, indexed []time.Duration
			for i := 0; i < 3; i++ {
				for _, on := range []bool{i%2 == 0, i%2 != 0} {
					d := measureDecisionApply(t, mode, on, perfReadEvents(t, path))
					if on {
						indexed = append(indexed, d)
					} else {
						control = append(control, d)
					}
				}
			}
			base, with := perfMedian(control), perfMedian(indexed)
			t.Logf("PERF %s baseline=%s indexed=%s", mode, base, with)
			require.LessOrEqual(t, with, base+base/20, "decision indexing adds at most five percent")
		})
	}
}

func measureDecisionApply(t *testing.T, mode string, index bool, events []*model.SyncEvent) time.Duration {
	t.Helper()
	s, err := sqlite.New(filepath.Join(t.TempDir(), "apply.db"), perfQuiet())
	require.NoError(t, err)
	defer func() { require.NoError(t, s.Close()) }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	existing := 0
	if mode == "pull" {
		sqlite.SeedDecisionDeleteTestMachineHash(t, s.WriteDB())
		require.NoError(t, s.CreateNode(ctx, perfNode(perfTickets+1)))
		existing = 1
	}
	apply := s.IdempotentApply
	if !index {
		sqlite.WithoutDecisionMaintenanceForTest(s)
		apply = func(ctx context.Context, tx *sql.Tx, e *model.SyncEvent) error {
			return sqlite.ApplyWithoutDecisionIndexForTest(ctx, s, tx, e)
		}
	}
	start := time.Now()
	for i := 0; i < len(events); i += perfBatch {
		require.NoError(t, s.WithTx(ctx, func(tx *sql.Tx) error {
			for _, e := range events[i:min(i+perfBatch, len(events))] {
				if err := apply(ctx, tx, e); err != nil {
					return err
				}
			}
			return nil
		}))
	}
	if index {
		require.NoError(t, s.CompleteDecisionCatchUp(ctx, false))
	}
	elapsed := time.Since(start)
	var count int
	require.NoError(t, s.WriteDB().QueryRowContext(ctx, "SELECT count(*) FROM sync_events").Scan(&count))
	require.Equal(t, existing+perfTickets+2*perfDecisions, count)
	if index || existing > 0 {
		want := 0
		if index {
			want = 2 * perfDecisions
		}
		require.NoError(t, s.WriteDB().QueryRowContext(ctx, "SELECT count(*) FROM decision_events").Scan(&count))
		require.Equal(t, want, count)
	}
	return elapsed
}

// Measure finding the changed ticket references and folding the actual cards.
func decisionReferenceGate(t *testing.T, s *sqlite.Store) {
	svc, err := service.NewDecisionService(service.NewSQLiteDecisionStore(s), service.DecisionConfig{Now: time.Now})
	require.NoError(t, err)
	var took []time.Duration
	for i := 1; i <= 7; i++ {
		ctx := t.Context()
		path := fmt.Sprintf("MTIX-%d", i)
		require.NoError(t, s.DeleteNode(ctx, path, false, "alice"))
		start := time.Now()
		var id string
		require.NoError(t, s.WriteDB().QueryRowContext(ctx, "SELECT decision_id FROM decision_ticket_refs WHERE ref_path=? AND idx=0", path).Scan(&id))
		v, err := svc.Show(ctx, id, "bob")
		took = append(took, time.Since(start))
		require.NoError(t, err)
		require.Equal(t, "ticket_deleted", v.Card.InvalidReason)
	}
	t.Logf("PERF ticket reference recompute median=%s", perfMedian(took))
	require.Less(t, perfMedian(took), 50*time.Millisecond)
}
