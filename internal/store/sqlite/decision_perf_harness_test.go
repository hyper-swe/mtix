// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// Shared MTIX-219.12 performance harness (ADR-008 §3.3 budgets). The live
// gates (decision_perf_gate_test.go), the apply and per-card guards that
// MTIX-219.47 and MTIX-219.48 add with their fixes, and the paired check
// (TestDecisionPerfProbe) all use this one fixture and span timer.

const (
	perfBatch     = 1000
	perfTickets   = 90000 // with 5k requests and 5k answers: 100k events
	perfDecisions = 5000  // 10k decision rows (ADR-008 §3.3)
)

// perfFixedTime keeps fixture payloads independent of the build clock.
var perfFixedTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func perfQuiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func perfEnvInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return def
}

func perfNode(i int) *model.Node {
	id := fmt.Sprintf("MTIX-%d", i)
	return &model.Node{ID: id, Project: "MTIX", Title: "Test " + id, Status: model.StatusOpen,
		NodeType: model.NodeTypeEpic, Priority: model.PriorityMedium, Weight: 1.0,
		CreatedAt: perfFixedTime, UpdatedAt: perfFixedTime, ContentHash: "h"}
}

// perfBuild fills s with tickets and, on the first decisions tickets, one
// request and one answer each. bulk creates the tickets in one transaction
// (CreateNodesInOneTxForTest) instead of one CreateNode each; the decision
// comments always take the service write path.
func perfBuild(ctx context.Context, t *testing.T, s *sqlite.Store, tickets, decisions int, bulk bool) (ticketsTook, decisionsTook time.Duration) {
	t.Helper()
	sqlite.SeedDecisionDeleteTestMachineHash(t, s.WriteDB())
	start := time.Now()
	if bulk {
		nodes := make([]*model.Node, 0, tickets)
		for i := 1; i <= tickets; i++ {
			nodes = append(nodes, perfNode(i))
		}
		require.NoError(t, sqlite.CreateNodesInOneTxForTest(ctx, s, nodes), "perf fixture build")
	} else {
		for i := 1; i <= tickets; i++ {
			require.NoError(t, s.CreateNode(ctx, perfNode(i)), "perf fixture build")
		}
	}
	ticketsTook = time.Since(start)
	start = time.Now()
	for i := 1; i <= decisions; i++ {
		res, err := s.WriteDecisionComment(ctx, sqlite.DecisionCommentWrite{TicketID: fmt.Sprintf("MTIX-%d", i), Author: "alice", To: "bob",
			Build: func(b sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
				return sqlite.DecisionCommentBuilt{Payload: requestJSON(t, b.Ticket, fmt.Sprintf("rk%d", i)), Body: "Decision?"}, nil
			}})
		require.NoError(t, err, "perf fixture build")
		_, err = s.WriteDecisionComment(ctx, sqlite.DecisionCommentWrite{Target: res.EventID, RequestSHA256: provenDigest(t, s, res.EventID), Author: "bob", To: "alice",
			Build: func(sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
				return sqlite.DecisionCommentBuilt{Payload: answerJSON(t, res.EventID, fmt.Sprintf("ak%d", i)), Body: "Answer"}, nil
			}})
		require.NoError(t, err, "perf fixture build")
	}
	return ticketsTook, time.Since(start)
}

// perfFixtureDeadline bounds the gate fixture build,
// so a slow fixture fails with a named cause instead of at the go test
// timeout (MTIX-219.12 s2 F2).
const perfFixtureDeadline = 10 * time.Minute

// perfFixtureBoard builds the gate fixture (bulk) at path and logs its cost.
func perfFixtureBoard(t *testing.T, path string) *sqlite.Store {
	t.Helper()
	s, err := sqlite.New(path, perfQuiet())
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	tickets, decisions := perfTickets, perfDecisions
	if os.Getenv("MTIX_PERF_GATE") != "1" {
		tickets, decisions = perfEnvInt("MTIX_PERF_TICKETS", perfTickets), perfEnvInt("MTIX_PERF_DECISIONS", perfDecisions)
	}
	require.LessOrEqual(t, decisions, tickets)
	ctx, cancel := context.WithTimeout(t.Context(), perfFixtureDeadline)
	defer cancel()
	tt, dt := perfBuild(ctx, t, s, tickets, decisions, true)
	require.NoError(t, ctx.Err(), "perf fixture build must finish within %s", perfFixtureDeadline)
	t.Logf("PERF fixture_tickets=%d ms=%d fixture_decisions=%d answers=%d ms=%d", tickets, tt.Milliseconds(), decisions, decisions, dt.Milliseconds())
	return s
}

// perfSpan returns a span that adds each decision-index write to *total.
func perfSpan(total *time.Duration) func() (stop func()) {
	return func() func() {
		start := time.Now()
		return func() { *total += time.Since(start) }
	}
}

// perfApply applies events as a clone or pull does (transactions of
// perfBatch, then the catch-up completion) and returns the wall time and the
// time spent in decision-index writes.
func perfApply(t *testing.T, s *sqlite.Store, events []*model.SyncEvent) (apply, index time.Duration) {
	t.Helper()
	ctx := t.Context()
	sqlite.SetDecisionIndexSpanForTest(s, perfSpan(&index))
	defer sqlite.SetDecisionIndexSpanForTest(s, nil)
	start := time.Now()
	for i := 0; i < len(events); i += perfBatch {
		batch := events[i:min(i+perfBatch, len(events))]
		require.NoError(t, s.WithTx(ctx, func(tx *sql.Tx) error {
			for _, e := range batch {
				if err := s.IdempotentApply(ctx, tx, e); err != nil {
					return err
				}
			}
			return nil
		}))
	}
	require.NoError(t, s.CompleteDecisionCatchUp(ctx, false))
	return time.Since(start), index
}

func perfWriteEvents(t *testing.T, s *sqlite.Store, path string, limit int) []*model.SyncEvent {
	t.Helper()
	events, err := s.ReadPendingEvents(t.Context(), limit)
	require.NoError(t, err)
	f, err := os.Create(path)
	require.NoError(t, err)
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	for _, e := range events {
		require.NoError(t, enc.Encode(e))
	}
	require.NoError(t, w.Flush())
	require.NoError(t, f.Close())
	return events
}

func perfReadEvents(t *testing.T, path string) []*model.SyncEvent {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	var out []*model.SyncEvent
	dec := json.NewDecoder(bufio.NewReader(f))
	for {
		var e model.SyncEvent
		err := dec.Decode(&e)
		if err == io.EOF {
			return out
		}
		require.NoError(t, err)
		out = append(out, &e)
	}
}

func perfMedian(d []time.Duration) time.Duration {
	if len(d) == 0 {
		return 0
	}
	c := append([]time.Duration(nil), d...)
	sort.Slice(c, func(i, j int) bool { return c[i] < c[j] })
	return c[len(c)/2]
}

func perfMax(d []time.Duration) time.Duration {
	var m time.Duration
	for _, x := range d {
		m = max(m, x)
	}
	return m
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// TestDecisionPerfProbe is the paired check, run by hand (MTIX_PERF_PROBE):
//
//	fixture: build the bulk fixture, write DIR/events.jsonl and DIR/base.db
//	         (the first 80%).
//	run:     time a clone (all events) and a pull (the last 20% onto base.db).
//
// The off build (scanDecisions disabled) runs the same binary code path.
func TestDecisionPerfProbe(t *testing.T) {
	phase, dir := os.Getenv("MTIX_PERF_PROBE"), os.Getenv("MTIX_PERF_PROBE_DIR")
	if phase == "" || dir == "" {
		t.Skip("set MTIX_PERF_PROBE=fixture|run and MTIX_PERF_PROBE_DIR")
	}
	switch phase {
	case "fixture":
		src := perfFixtureBoard(t, filepath.Join(dir, "src.db"))
		events := perfWriteEvents(t, src, filepath.Join(dir, "events.jsonl"), 10*(perfTickets+2*perfDecisions))
		t.Logf("PROBE fixture_events=%d", len(events))
		base, err := sqlite.New(filepath.Join(dir, "base.db"), perfQuiet())
		require.NoError(t, err)
		perfApply(t, base, events[:len(events)*8/10])
		require.NoError(t, base.Close())
		t.Logf("PROBE fixture_base_events=%d", len(events)*8/10)
	case "run":
		events := perfReadEvents(t, filepath.Join(dir, "events.jsonl"))
		tmp := t.TempDir()
		clone, err := sqlite.New(filepath.Join(tmp, "clone.db"), perfQuiet())
		require.NoError(t, err)
		defer func() { _ = clone.Close() }()
		apply, index := perfApply(t, clone, events)
		t.Logf("PROBE events=%d", len(events))
		t.Logf("PROBE clone_apply_ms=%d clone_index_ms=%d clone_share=%.4f", apply.Milliseconds(), index.Milliseconds(), float64(index)/float64(apply))
		b, err := os.ReadFile(filepath.Join(dir, "base.db"))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(tmp, "pull.db"), b, 0o600))
		pull, err := sqlite.New(filepath.Join(tmp, "pull.db"), perfQuiet())
		require.NoError(t, err)
		defer func() { _ = pull.Close() }()
		apply, index = perfApply(t, pull, events[len(events)*8/10:])
		t.Logf("PROBE pull_events=%d", len(events)-len(events)*8/10)
		t.Logf("PROBE pull_apply_ms=%d pull_index_ms=%d pull_share=%.4f", apply.Milliseconds(), index.Milliseconds(), float64(index)/float64(apply))
	default:
		t.Fatalf("MTIX_PERF_PROBE=%q", phase)
	}
}
