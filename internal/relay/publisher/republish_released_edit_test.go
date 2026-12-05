// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/stretchr/testify/require"
)

// rsOf returns the relay sequence the event was first published at.
func (r *rig) rsOf(t *testing.T, id string) uint64 {
	t.Helper()
	files, _, err := segment.ListSegments(r.segDir)
	require.NoError(t, err)
	for i, f := range files {
		res, err := segment.ScanFile(f.Path, segment.ScanOptions{
			Sealed: i < len(files)-1, Key: testKey, ExpectPeerID: testPeerID,
		})
		require.NoError(t, err)
		for _, rec := range res.Records {
			var e struct {
				EventID string `json:"event_id"`
			}
			require.NoError(t, json.Unmarshal(rec.Payload, &e))
			if e.EventID == id {
				return rec.RS
			}
		}
	}
	t.Fatalf("event %s is not on the medium", id)
	return 0
}

// TestRepublishFrom_CreationPosition_ReEmitsReleasedEditPublishedLater is
// FR-21 §6.8 for a held edit: the edit's creation reached the journal after
// it, so the creation goes out first (relay sequence 2) and the released edit
// after it (relay sequence 3) although the edit has the LOWER journal
// position. A reader that lost everything from the creation on is repaired
// with RepublishFrom(creation), and must get the edit again, after the
// creation.
func TestRepublishFrom_CreationPosition_ReEmitsReleasedEditPublishedLater(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	h := r.newHeldEdit(t, 1)
	p := r.restart(t, r.config())
	_, err := p.PublishPending(ctx)
	require.NoError(t, err)
	h.relog()
	r.converge(t, p)
	r.requireReleasedOnceAfter(t, h.tc, h.e)
	rsCreation, rsEdit := r.rsOf(t, h.tc), r.rsOf(t, h.e[0])
	require.Equal(t, uint64(2), rsCreation)
	require.Equal(t, uint64(3), rsEdit)
	seqs := r.journalSeqs(t, []string{h.tc, h.e[0]})
	require.Less(t, seqs[h.e[0]], seqs[h.tc], "the edit has the lower journal position")

	// The count it returns is the journal rows of the ordinary batch; the
	// edit goes out through the release run, so the medium is what is checked.
	_, err = p.RepublishFrom(ctx, rsCreation)
	require.NoError(t, err)
	r.converge(t, p)

	m := r.medium(t)
	require.Len(t, m.find(h.tc), 2, "the creation is re-emitted")
	require.Len(t, m.find(h.e[0]), 2, "the edit published at a later relay sequence is re-emitted")
	requireEveryEditFollowsACreation(t, m, h.tc, h.e)
	next := r.restart(t, r.config())
	r.converge(t, next)
	require.False(t, next.Diverged(), "the newest segment is in journal order")
}

// TestRepublishFrom_ReleaseRunUncommittedAtKill_AdoptedBeforeTheRewind: a kill
// left the edit's release run on the medium (relay sequence 3) and not
// committed, with the edit at the lower journal position and its creation
// above it. The floor of RepublishFrom(creation) reaches the edit, so the run
// must be adopted before the rewind: otherwise its row goes back to held
// while its record stays ahead of the store, and the writer cannot open.
func TestRepublishFrom_ReleaseRunUncommittedAtKill_AdoptedBeforeTheRewind(t *testing.T) {
	for _, reuseKilled := range []bool{false, true} {
		name := "fresh publisher"
		if reuseKilled {
			name = "killed publisher reused"
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			ctx := context.Background()
			h := r.newHeldEdit(t, 1)
			_, err := r.restart(t, r.config()).PublishPending(ctx)
			require.NoError(t, err)
			h.relog()
			cj := &crashJournal{Journal: r.store, failCommitAt: 1}
			cfg := r.config()
			cfg.Journal = cj
			killed := r.restart(t, cfg)
			for i := 0; i < 4 && !errors.Is(err, errSimulatedKill); i++ {
				_, err = killed.PublishPending(ctx)
			}
			require.Equal(t, 1, cj.commits, "the kill left a release run uncommitted")
			seqs := r.journalSeqs(t, []string{h.e[0], h.tc})
			require.Less(t, seqs[h.e[0]], seqs[h.tc], "the edit is below its creation in the journal")
			rs := r.rsOf(t, h.tc)

			rep := killed
			if !reuseKilled {
				rep = r.restart(t, r.config())
			}
			_, err = rep.RepublishFrom(ctx, rs)
			require.NoError(t, err)
			r.converge(t, rep)
			m := r.medium(t)
			require.Len(t, m.find(h.tc), 2, "the creation is re-sent")
			require.Len(t, m.find(h.e[0]), 2, "the edit is on the medium, adopted, and re-sent after the creation")
			requireEveryEditFollowsACreation(t, m, h.tc, h.e)
			next := r.restart(t, r.config())
			r.converge(t, next)
			require.False(t, next.Diverged(), "the newest segment is in journal order")
		})
	}
}

// TestRepublishFrom_ReleasedEditAtLowerJournalPosition_ReEmitsEveryRecordFromThePosition
// is the floor table: the journal is x, edit (seq 3), creation (seq 4,
// relogged later), y; the medium is x (rs 1), creation (rs 2), edit (rs 3),
// y (rs 4). Every record published at or after fromRS is sent again, the edit
// never ahead of its creation, whichever side of the creation fromRS falls.
func TestRepublishFrom_ReleasedEditAtLowerJournalPosition_ReEmitsEveryRecordFromThePosition(t *testing.T) {
	tests := []struct {
		name      string
		from      string // which event's relay sequence is the floor: x, creation, edit, y
		wantTwice []string
		wantOnce  []string
	}{
		{"from the first record", "x", []string{"x", "tc", "e", "y"}, nil},
		{"from the creation, the edit follows it", "tc", []string{"tc", "e", "y"}, []string{"x"}},
		{"from the edit, between the creation and the later records", "e", []string{"tc", "e", "y"}, []string{"x"}},
		{"from after both", "y", []string{"y"}, []string{"x", "tc", "e"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			ctx := context.Background()
			h := r.newHeldEdit(t, 1)
			p := r.restart(t, r.config())
			_, err := p.PublishPending(ctx)
			require.NoError(t, err)
			h.relog()
			r.converge(t, p)
			y := r.task(t, "PROJ-3", "")
			r.converge(t, p)
			ids := map[string]string{"x": h.x, "tc": h.tc, "e": h.e[0], "y": y}
			rs := r.rsOf(t, ids[tt.from])

			_, err = p.RepublishFrom(ctx, rs)
			require.NoError(t, err)
			r.converge(t, p)

			m := r.medium(t)
			for _, k := range tt.wantTwice {
				require.Len(t, m.find(ids[k]), 2, "%s is re-sent", k)
			}
			for _, k := range tt.wantOnce {
				require.Len(t, m.find(ids[k]), 1, "%s is not re-sent", k)
			}
			requireEveryEditFollowsACreation(t, m, h.tc, h.e)
			next := r.restart(t, r.config())
			r.converge(t, next)
			require.False(t, next.Diverged(), "the newest segment is in journal order")
		})
	}
}
