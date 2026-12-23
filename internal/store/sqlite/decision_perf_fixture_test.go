// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// perfDump renders the journal and every decision table of the board at path
// with event ids (and so uids) replaced by their journal position, clock
// values (columns ending _at, payload created_at) reduced to set/unset, and
// values hashed from raw ids (payload_sha256, short_id) reduced to set/unset,
// so two builds compare row for row.
func perfDump(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	ids := perfColumn(t, db, `SELECT event_id FROM sync_events ORDER BY rowid`)
	pairs := make([]string, 0, 2*len(ids))
	for i, id := range ids {
		pairs = append(pairs, id, fmt.Sprintf("E%d", i+1))
	}
	norm := strings.NewReplacer(pairs...)
	clockInPayload := regexp.MustCompile(`"created_at":"[^"]*"`)
	var out []string
	dump := func(table, query string) {
		rows, err := db.QueryContext(t.Context(), query)
		require.NoError(t, err)
		defer func() { _ = rows.Close() }()
		cols, err := rows.Columns()
		require.NoError(t, err)
		for rows.Next() {
			vals := make([]sql.NullString, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			require.NoError(t, rows.Scan(ptrs...))
			line := table
			for i, c := range cols {
				v := clockInPayload.ReplaceAllString(norm.Replace(vals[i].String), `"created_at":"set"`)
				if strings.HasSuffix(c, "_at") || c == "deadline" || c == "payload_sha256" || c == "short_id" {
					v = fmt.Sprint(vals[i].Valid)
				}
				if !vals[i].Valid {
					v = "NULL"
				}
				line += " " + c + "=" + v
			}
			out = append(out, line)
		}
		require.NoError(t, rows.Err())
	}
	// Ticket payloads carry build-time clocks; decision payloads must match.
	dump("journal", `SELECT op_type, node_id, author_id, CASE WHEN op_type='comment' THEN payload END AS payload FROM sync_events ORDER BY rowid`)
	for _, table := range []string{"decision_events", "decision_index", "decision_ticket_refs", "decision_local_writes",
		"decision_first_seen", "decision_index_meta", "decision_local_meta", "decision_acks"} {
		dump(table, "SELECT * FROM "+table+" ORDER BY rowid")
	}
	return out
}

func perfColumn(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), query)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var v string
		require.NoError(t, rows.Scan(&v))
		out = append(out, v)
	}
	require.NoError(t, rows.Err())
	return out
}

// The gate fixture creates its tickets in one transaction. That must leave
// the same journal and decision tables as one CreateNode per ticket.
func TestDecisionPerfFixture_BulkMatchesServicePath(t *testing.T) {
	dir := t.TempDir()
	build := func(name string, bulk bool) []string {
		path := filepath.Join(dir, name+".db")
		s, err := sqlite.New(path, perfQuiet())
		require.NoError(t, err)
		perfBuild(t.Context(), t, s, 40, 12, bulk)
		require.NoError(t, s.Close())
		return perfDump(t, path)
	}
	service, bulk := build("service", false), build("bulk", true)
	require.Equal(t, service, bulk)
	require.Contains(t, strings.Join(bulk, "\n"), "decision_events ", "the fixture must index decisions")
}

// Every decision-index write on the apply path reports a span: the per-event
// scan, the write-transaction maintenance and the catch-up completion
// (MTIX-219.12). The span sees its caller, so a missing site is named.
func TestDecisionIndexSpan_CoversEveryApplyPathWrite(t *testing.T) {
	ctx := t.Context()
	src, err := sqlite.New(filepath.Join(t.TempDir(), "src.db"), perfQuiet())
	require.NoError(t, err)
	defer func() { _ = src.Close() }()
	perfBuild(t.Context(), t, src, 3, 2, false)
	events, err := src.ReadPendingEvents(ctx, 100)
	require.NoError(t, err)

	dst, err := sqlite.New(filepath.Join(t.TempDir(), "dst.db"), perfQuiet())
	require.NoError(t, err)
	defer func() { _ = dst.Close() }()
	sites := map[string]int{}
	var total time.Duration
	timer := perfSpan(&total)
	sqlite.SetDecisionIndexSpanForTest(dst, func() func() {
		pc := make([]uintptr, 8)
		frames := runtime.CallersFrames(pc[:runtime.Callers(3, pc)])
		f, _ := frames.Next()
		sites[f.Function[strings.LastIndex(f.Function, ".")+1:]]++
		return timer()
	})
	require.NoError(t, dst.WithTx(ctx, func(tx *sql.Tx) error {
		require.Equal(t, 1, sites["maintainDecisions"], "preparation span before apply")
		for _, e := range events {
			if err := dst.IdempotentApply(ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	}))
	require.Equal(t, 2, sites["maintainDecisions"], "fresh board baseline span after apply")
	require.NoError(t, dst.CompleteDecisionCatchUp(ctx, false))

	require.Equal(t, len(events), sites["dispatchAndIndex"], "one span per applied event: %v", sites)
	require.Positive(t, sites["maintainDecisions"], "write-transaction maintenance must be spanned: %v", sites)
	require.Positive(t, sites["CompleteDecisionCatchUpTx"], "catch-up completion must be spanned: %v", sites)
	// insertEmittedEvent (sync_emit.go, local emit) is deliberately unspanned:
	// the budget is on clone and pull apply, which never emits (decision_span.go).
	require.Zero(t, sites["insertEmittedEvent"], "the apply path must not emit: %v", sites)
	require.Positive(t, total)
}
