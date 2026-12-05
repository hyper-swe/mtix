// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher_test

import (
	"context"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/publisher"
	"github.com/stretchr/testify/require"
)

// TestPublisher_RepublishFromAndResetPeerAcrossOwedRow_DoNotResendEditAheadOfCreation
// is design r3 T7: a gap repair (RepublishFrom) and a restore reset
// (ResetPeer) replay the journal from a floor below a released edit. The
// replay passes through the same in-order decision, so the edit is never
// re-sent ahead of its creation, and the next start's tail check passes.
func TestPublisher_RepublishFromAndResetPeerAcrossOwedRow_DoNotResendEditAheadOfCreation(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name   string
		replay func(t *testing.T, p *publisher.Publisher)
	}{
		{"RepublishFrom", func(t *testing.T, p *publisher.Publisher) {
			_, err := p.RepublishFrom(ctx, 1)
			require.NoError(t, err)
		}},
		{"ResetPeer", func(t *testing.T, p *publisher.Publisher) {
			require.NoError(t, p.ResetPeer(ctx, 0, 1))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			h := r.newHeldEdit(t, 1)
			p, err := publisher.New(r.config())
			require.NoError(t, err)
			_, err = p.PublishPending(ctx)
			require.NoError(t, err)
			h.relog()
			r.converge(t, p)
			r.requireReleasedOnceAfter(t, h.tc, h.e)

			tt.replay(t, p)
			r.converge(t, p)
			requireEveryEditFollowsACreation(t, r.medium(t), h.tc, h.e)

			next := r.restart(t, r.config())
			r.converge(t, next)
			require.False(t, next.Diverged(), "the newest segment is in journal order")
		})
	}
}
