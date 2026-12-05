// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/publisher"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/stretchr/testify/require"
)

// Crashes around the hold and the release of relay events of a task with no
// logged creation (MTIX-112.17.16.37.2, design r3 T4, audit r3 N1-N3). Every
// restart is a new publisher over the same store and medium, so the §5.7
// start check and the §6.2a adopt-by-content check both run.

// heldBacklog is the audit r3 N1 state: BatchLimit 4, ten held edits of one
// task, whose creation then arrives, with the publisher killed after chunk k
// of the release run is appended and before it is committed.
type heldBacklog struct {
	r       *rig
	h       *heldEdit
	cfg     publisher.Config // plain: what the restart runs
	crashed []string         // the medium at the kill
	commits int              // release commits the publisher reached
}

func newHeldBacklog(t *testing.T, killAfterChunk int) *heldBacklog {
	t.Helper()
	r := newRig(t)
	h := r.newHeldEdit(t, 10)
	cfg := r.config()
	cfg.BatchLimit = 4
	b := &heldBacklog{r: r, h: h, cfg: cfg}
	ctx := context.Background()

	p, err := publisher.New(cfg)
	require.NoError(t, err)
	for i := 0; i < 4; i++ { // the held rows are read through in batches of 4
		_, err = p.PublishPending(ctx)
		require.NoError(t, err)
	}
	require.Equal(t, []string{h.x}, r.publishedEvents(t),
		"ten edits of a task with no logged creation are held, none is framed")

	h.relog()
	cj := &crashJournal{Journal: r.store, failCommitAt: killAfterChunk}
	crashing := cfg
	crashing.Journal = cj
	p2, err := publisher.New(crashing)
	require.NoError(t, err)
	for i := 0; i < 12 && !errors.Is(err, errSimulatedKill); i++ {
		_, err = p2.PublishPending(ctx)
	}
	b.commits = cj.commits
	b.crashed = r.publishedEvents(t)
	return b
}

// TestPublisher_HeldBacklogOverBatchLimit_ReleasedInChunksWithinAheadBound is
// audit r3 N1: a release run is appended in chunks of at most the batch limit,
// each committed before the next, so a kill after any chunk leaves the medium
// ahead of the cursor by at most the bound. The restart adopts with no
// RELAY_PEER_ID_CONFLICT and every held edit follows its creation.
func TestPublisher_HeldBacklogOverBatchLimit_ReleasedInChunksWithinAheadBound(t *testing.T) {
	for _, chunk := range []int{1, 2, 3} {
		t.Run("kill after chunk "+string(rune('0'+chunk)), func(t *testing.T) {
			b := newHeldBacklog(t, chunk)
			require.Equal(t, chunk, b.commits, "the kill hit the commit of release chunk %d", chunk)

			p := b.r.restart(t, b.cfg)
			for i := 0; i < 8; i++ {
				_, err := p.PublishPending(context.Background())
				require.NoError(t, err, "pass %d", i+1)
				require.NotErrorIs(t, err, segment.ErrPeerIDConflict)
			}
			require.False(t, p.Diverged())
			b.r.requireReleasedOnceAfter(t, b.h.tc, b.h.e)
		})
	}
}

// TestPublisher_ReleaseRunCrashMidRun_AdoptsPrefixAndSendsRestOnce is audit r3
// N1/N4: after the kill, part of the run is on the medium. The restart keeps
// that prefix where it is, sends the rest once, and the next start's tail
// check passes.
func TestPublisher_ReleaseRunCrashMidRun_AdoptsPrefixAndSendsRestOnce(t *testing.T) {
	b := newHeldBacklog(t, 1)
	require.Equal(t, 1, b.commits, "the kill hit the first release commit")
	require.Greater(t, len(b.crashed), 2, "part of the run is on the medium: x, the creation and a chunk")

	p := b.r.restart(t, b.cfg)
	b.r.converge(t, p)
	after := b.r.publishedEvents(t)
	require.Equal(t, b.crashed, after[:len(b.crashed)], "the prefix on the medium stays where it was")
	b.r.requireReleasedOnceAfter(t, b.h.tc, b.h.e)

	next := b.r.restart(t, b.cfg)
	b.r.converge(t, next)
	require.False(t, next.Diverged(), "the next start's tail check finds the newest segment in journal order")
}

// TestPublisher_CrashAroundHoldAndRelease_RestartsWithoutPeerConflict is
// design r3 T4: a kill at each of the three cut points leaves a state the
// restart resumes from with no operator step. The held edit then follows its
// creation, once, in journal order.
func TestPublisher_CrashAroundHoldAndRelease_RestartsWithoutPeerConflict(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name  string
		crash func(t *testing.T, r *rig, h *heldEdit)
	}{
		{"after the hold is recorded, before the append", func(t *testing.T, r *rig, h *heldEdit) {
			h.relog()
			require.NoError(t, os.Chmod(r.segDir, 0o500)) // the writer cannot open: nothing is appended
			p, err := publisher.New(r.config())
			require.NoError(t, err)
			_, err = p.PublishPending(ctx)
			require.Error(t, err)
			require.NoError(t, os.Chmod(r.segDir, 0o700))
		}},
		{"after the append, before the cursor advance", func(t *testing.T, r *rig, h *heldEdit) {
			h.relog()
			cfg := r.config()
			cfg.Journal = &crashJournal{Journal: r.store, failAdvanceAt: 1}
			p, err := publisher.New(cfg)
			require.NoError(t, err)
			_, err = p.PublishPending(ctx)
			require.ErrorIs(t, err, errSimulatedKill)
		}},
		{"after the release append, before its commit", func(t *testing.T, r *rig, h *heldEdit) {
			p, err := publisher.New(r.config())
			require.NoError(t, err)
			_, err = p.PublishPending(ctx)
			require.NoError(t, err)
			h.relog()
			cj := &crashJournal{Journal: r.store, failCommitAt: 1}
			cfg := r.config()
			cfg.Journal = cj
			p2, err := publisher.New(cfg)
			require.NoError(t, err)
			for i := 0; i < 4 && !errors.Is(err, errSimulatedKill); i++ {
				_, err = p2.PublishPending(ctx)
			}
			require.Equal(t, 1, cj.commits, "the kill must hit a release commit")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			h := r.newHeldEdit(t, 1)
			tt.crash(t, r, h)

			p := r.restart(t, r.config())
			r.converge(t, p)
			require.False(t, p.Diverged())
			r.requireReleasedOnceAfter(t, h.tc, h.e)
			next := r.restart(t, r.config())
			r.converge(t, next)
			require.False(t, next.Diverged())
		})
	}
}

// TestPublisher_HeldRowInCrashedBatch_AdoptsPublishSequence is audit r3 N4:
// the batch is [x, held edit, y] and the kill comes before the advance. The
// medium holds x and y; the restart adopts [x, y] (the publish sequence leaves
// out the held row) with no RELAY_PEER_ID_CONFLICT, and the held edit is not
// on the medium.
func TestPublisher_HeldRowInCrashedBatch_AdoptsPublishSequence(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	x := r.task(t, loggedTask, "")
	r.task(t, unloggedTask, "")
	held := r.edit(t, unloggedTask, "edit a")
	r.unlog(t, unloggedTask)
	y := r.task(t, "PROJ-3", "")

	cfg := r.config()
	cfg.Journal = &crashJournal{Journal: r.store, failAdvanceAt: 1}
	p, err := publisher.New(cfg)
	require.NoError(t, err)
	_, err = p.PublishPending(ctx)
	require.ErrorIs(t, err, errSimulatedKill)

	restarted := r.restart(t, r.config())
	_, err = restarted.PublishPending(ctx)
	require.NoError(t, err, "the restart adopts the publish sequence with no operator step")
	require.NotErrorIs(t, err, segment.ErrPeerIDConflict)
	require.Equal(t, []string{x, y}, r.publishedEvents(t), "x and y once each; the held edit is not framed")
	r.requireAbsent(t, held, "no creation of its task is journaled")
}

// TestPublisher_OwedRowPastCursor_NotReleasedUntilCursorPasses is audit r3 N2:
// a held edit the cursor has not reached (the kill came before the advance)
// is not released ahead of the cursor. It goes through the ordinary decision
// again when the batch reaches it, and goes out once, after its creation,
// leaving the newest segment in journal order.
func TestPublisher_OwedRowPastCursor_NotReleasedUntilCursorPasses(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	h := r.newHeldEdit(t, 1)

	cfg := r.config()
	cfg.Journal = &crashJournal{Journal: r.store, failAdvanceAt: 1}
	p, err := publisher.New(cfg)
	require.NoError(t, err)
	_, err = p.PublishPending(ctx)
	require.ErrorIs(t, err, errSimulatedKill, "the kill comes after x is appended, before the advance")
	h.relog() // the creation arrives while the held edit is past the cursor

	restarted := r.restart(t, r.config())
	r.converge(t, restarted)
	r.requireReleasedOnceAfter(t, h.tc, h.e)
	next := r.restart(t, r.config())
	r.converge(t, next)
	require.False(t, next.Diverged(), "the newest segment is in journal order")
}

// TestPublisher_ResetPeerWithReleasingRows_NoDivergeOnRestart is audit r3 N2:
// the operator resets the peer while a release run is uncommitted. The rewind
// turns the releasing rows above the floor back to held, so the republished
// history never puts the edit ahead of its creation, and the next start's
// tail check passes.
func TestPublisher_ResetPeerWithReleasingRows_NoDivergeOnRestart(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	h := r.newHeldEdit(t, 1)
	p, err := publisher.New(r.config())
	require.NoError(t, err)
	_, err = p.PublishPending(ctx)
	require.NoError(t, err)
	h.relog()
	cj := &crashJournal{Journal: r.store, failCommitAt: 1}
	cfg := r.config()
	cfg.Journal = cj
	killed, err := publisher.New(cfg)
	require.NoError(t, err)
	for i := 0; i < 4 && !errors.Is(err, errSimulatedKill); i++ {
		_, err = killed.PublishPending(ctx)
	}
	require.Equal(t, 1, cj.commits, "the kill left a release run uncommitted")

	reset := r.restart(t, r.config())
	require.NoError(t, reset.ResetPeer(ctx, 0, 1))
	r.converge(t, reset)
	requireEveryEditFollowsACreation(t, r.medium(t), h.tc, h.e)

	next := r.restart(t, r.config())
	r.converge(t, next)
	require.False(t, next.Diverged(), "the next start's tail check finds the newest segment in journal order")
}

// requireEveryEditFollowsACreation fails unless the i-th appearance of each
// held event is preceded by the i-th appearance of its creation: a republish
// re-sends both, and the edit must never lead.
func requireEveryEditFollowsACreation(t *testing.T, m medium, creation string, held []string) {
	t.Helper()
	cs := m.find(creation)
	for _, id := range held {
		es := m.find(id)
		require.NotEmpty(t, es, "held event %s is on the medium", id)
		require.GreaterOrEqual(t, len(cs), len(es), "every appearance of %s has a creation before it", id)
		for i, e := range es {
			require.Greater(t, e.flat, cs[i].flat, "appearance %d of %s precedes its creation", i+1, id)
		}
	}
}
