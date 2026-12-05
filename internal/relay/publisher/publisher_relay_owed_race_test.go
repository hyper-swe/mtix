// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/publisher"
	"github.com/stretchr/testify/require"
)

// TestPublisher_ConcurrentOnCommitAndTick_OwedRowsRace runs the on-commit
// trigger and the tick against one publisher while held rows are being
// released (design r2/r3 T9, run under -race). However the passes
// interleave, every held edit goes out once, after its creation.
func TestPublisher_ConcurrentOnCommitAndTick_OwedRowsRace(t *testing.T) {
	r := newRig(t)
	h := r.newHeldEdit(t, 3)
	ctx := context.Background()
	p, err := publisher.New(r.config())
	require.NoError(t, err)
	_, err = p.PublishPending(ctx)
	require.NoError(t, err)
	h.relog()

	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 3; j++ {
				p.OnCommit()()
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 3; j++ {
				if _, passErr := p.PublishPending(ctx); passErr != nil && !errors.Is(passErr, publisher.ErrPublishBusy) {
					errs <- passErr
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		require.NoError(t, e)
	}

	r.converge(t, p)
	r.requireReleasedOnceAfter(t, h.tc, h.e)
}
