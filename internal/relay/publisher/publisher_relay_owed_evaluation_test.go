// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher_test

import (
	"context"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/publisher"
	"github.com/stretchr/testify/require"
)

// DOCUMENTED ABSENCE (compile-red on main; build tag redfirst_37_2 keeps the
// rest of the package compiling, and the loop drops the tag once the seam
// exists): this file needs the evaluation
// counter seam publisher.Config.OnOwedEvaluation, which design r3 section 5
// (T8) asks for and main does not have. Main has no owed evaluation at all, so
// there is nothing to count. The loop's first commit adds the seam as a stub
// that is never called; the assertions below then fail by behaviour until the
// evaluation exists. The field name and shape (func(), called once per
// evaluation of the owed rows) are this file's proposal.

// TestPublisher_OwedEvaluation_RunsOncePerFramedCreateAndNeverWithout is
// design r3 T8 (rewritten) with audit r3 S2: the owed rows are evaluated on
// every tick, and on an on-commit pass only when that pass framed a creation
// or an event of an owed task. The on-commit trigger is publisher.OnCommit,
// the tick is publisher.PublishPending.
func TestPublisher_OwedEvaluation_RunsOncePerFramedCreateAndNeverWithout(t *testing.T) {
	r := newRig(t)
	h := r.newHeldEdit(t, 1)
	ctx := context.Background()
	evaluations := 0
	cfg := r.config()
	cfg.OnOwedEvaluation = func() { evaluations++ }
	p, err := publisher.New(cfg)
	require.NoError(t, err)
	_, err = p.PublishPending(ctx) // the first pass of a run
	require.NoError(t, err)

	evaluations = 0
	r.task(t, "PROJ-3", "") // a creation of an unrelated task
	p.OnCommit()()
	require.Zero(t, evaluations, "an on-commit pass that framed nothing of an owed task evaluates no owed row")

	_, err = p.PublishPending(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, evaluations, "a tick evaluates the owed rows once, whatever it framed")

	evaluations = 0
	h.relog()
	p.OnCommit()()
	require.Equal(t, 1, evaluations, "an on-commit pass that framed the creation of an owed task evaluates once")

	r.converge(t, p)
	r.requireReleasedOnceAfter(t, h.tc, h.e)
}
