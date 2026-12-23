// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

// stepContext runs step once, on the first cancellation check made from the
// function named at. It orders another action inside a running call without a
// product seam and without a sleep.
type stepContext struct {
	context.Context //nolint:containedctx // the test context is the seam
	at              string
	step            func()
	ran             atomic.Bool
}

func (c *stepContext) Done() <-chan struct{} {
	pc := make([]uintptr, 32)
	frames := runtime.CallersFrames(pc[:runtime.Callers(2, pc)])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, "."+c.at) {
			if c.ran.CompareAndSwap(false, true) {
				c.step()
			}
			break
		}
		if !more {
			break
		}
	}
	return c.Context.Done()
}

// MTIX-219.54: a read whose snapshot predates the first write of a
// diagnose-only store must not report the proofs lost when that write adds the
// owed table and commits before the read reaches them.
func TestDecisionProofTable_FirstWriteDuringRead_ReadsOldSnapshot(t *testing.T) {
	s, path := newDurabilityTestStore(t)
	require.NoError(t, s.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
	seedCountEvent(t, s, 1, "comment", decisionComment)
	// A raw insert on the store's own writer leaves the cached journal probe
	// current, so ask for the index explicitly.
	require.NoError(t, s.ReindexDecisions(t.Context()))
	_, err := s.writeDB.ExecContext(t.Context(), `DROP TABLE decision_local_proofs`)
	require.NoError(t, err)
	require.NoError(t, s.Close())

	diagnosed, err := NewForDiagnosis(path, s.logger, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, diagnosed.Close()) })

	// readDecisionDeletes runs after the first query of the read, so the
	// snapshot is taken, and before the proofs are read.
	var writeErr error
	ctx := &stepContext{Context: t.Context(), at: "readDecisionDeletes", step: func() {
		writeErr = diagnosed.WithTx(t.Context(), func(*sql.Tx) error { return nil })
	}}
	journal, err := diagnosed.LoadDecisionJournal(ctx, "count-1")
	require.True(t, ctx.ran.Load(), "the write ran inside the read")
	require.NoError(t, writeErr)
	require.NoError(t, err)
	require.Empty(t, journal.LocalProofs)

	var rows int
	require.NoError(t, diagnosed.writeDB.QueryRowContext(t.Context(),
		`SELECT count(*) FROM decision_local_proofs`).Scan(&rows), "the write added the table")
	require.Zero(t, rows)
}
