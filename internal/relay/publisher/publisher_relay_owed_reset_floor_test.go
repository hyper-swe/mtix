// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestPublisher_ResetPeerWithFloor_ReleasingEditNeverPrecedesItsCreation
// (MTIX-112.17.16.37.2, FR-21 §6.2a item 4): the operator resets the peer
// while a release run is uncommitted, with a floor that may fall between the
// releasing edit and the creation it waits for. Whatever the floor, the
// rewind returns the releasing rows to held, so the new epoch never re-sends
// the edit ahead of its creation.
func TestPublisher_ResetPeerWithFloor_ReleasingEditNeverPrecedesItsCreation(t *testing.T) {
	tests := []struct {
		name  string
		floor func(editSeq int64) int64
	}{
		{"floor 0", func(_ int64) int64 { return 0 }},
		{"floor at the edit, below its creation", func(editSeq int64) int64 { return editSeq }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			ctx := context.Background()
			h := r.newHeldEdit(t, 1)
			p := r.restart(t, r.config())
			_, err := p.PublishPending(ctx)
			require.NoError(t, err)
			h.relog() // the creation arrives after the edit, at a higher journal seq
			cj := &crashJournal{Journal: r.store, failCommitAt: 1}
			cfg := r.config()
			cfg.Journal = cj
			killed := r.restart(t, cfg)
			for i := 0; i < 4 && !errors.Is(err, errSimulatedKill); i++ {
				_, err = killed.PublishPending(ctx)
			}
			require.Equal(t, 1, cj.commits, "the kill left a release run uncommitted")
			seqs := r.journalSeqs(t, []string{h.e[0], h.tc})
			require.Less(t, seqs[h.e[0]], seqs[h.tc], "the edit precedes its creation in the journal")

			reset := r.restart(t, r.config())
			require.NoError(t, reset.ResetPeer(ctx, tt.floor(seqs[h.e[0]]), 1))
			r.converge(t, reset)
			requireEveryEditFollowsACreation(t, r.medium(t), h.tc, h.e)

			next := r.restart(t, r.config())
			r.converge(t, next)
			require.False(t, next.Diverged(), "the next start's tail check finds the newest segment in journal order")
		})
	}
}
