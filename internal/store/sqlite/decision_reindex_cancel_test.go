// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// doneCounter cancels its context at the at-th call to Done and counts the
// calls made after that, so a test can cancel a rebuild part way through
// without a clock.
type doneCounter struct {
	context.Context
	cancel context.CancelFunc
	at     int64
	calls  atomic.Int64
}

func (c *doneCounter) Done() <-chan struct{} {
	if c.calls.Add(1) == c.at {
		c.cancel()
	}
	return c.Context.Done()
}

func newDoneCounter(parent context.Context, at int64) *doneCounter {
	ctx, cancel := context.WithCancel(parent)
	return &doneCounter{Context: ctx, cancel: cancel, at: at}
}

// TestReindexDecisions_StopsAtContextCancel proves the full rebuild stops
// soon after its context is cancelled and rolls back, so the perf gate's
// deadline bounds a slow reindex (MTIX-219.12 s2 F2).
func TestReindexDecisions_StopsAtContextCancel(t *testing.T) {
	s, err := sqlite.New(filepath.Join(t.TempDir(), "cancel.db"), perfQuiet())
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	perfBuild(t.Context(), t, s, 60, 60, true)
	cards, err := sqlite.DecisionIndexRowsForTest(t.Context(), s)
	require.NoError(t, err)
	require.Equal(t, 60, cards)

	// A full rebuild without cancel: how many times it consults the context.
	full := newDoneCounter(t.Context(), -1)
	require.NoError(t, s.ReindexDecisions(full))
	full.cancel()
	total := full.calls.Load()
	require.Greater(t, total, int64(120), "the rebuild must consult its context at least once per decision event")

	// Cancel half way: the rebuild returns the cancel and stops promptly.
	half := newDoneCounter(t.Context(), total/2)
	err = s.ReindexDecisions(half)
	half.cancel()
	require.Error(t, err, "a cancelled rebuild must fail")
	require.True(t, errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "interrupt"), "a cancelled rebuild must return the cancel: %v", err)
	after := half.calls.Load() - total/2
	require.Less(t, after, total/4, "the rebuild must stop soon after the cancel (consulted the context %d more times of %d)", after, total)

	// The cancelled rebuild rolled back: the cards are intact, and a new rebuild works.
	cards, err = sqlite.DecisionIndexRowsForTest(t.Context(), s)
	require.NoError(t, err)
	require.Equal(t, 60, cards)
	require.NoError(t, s.ReindexDecisions(t.Context()))
}
