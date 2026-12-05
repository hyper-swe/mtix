// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher_test

import (
	"os"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/stretchr/testify/require"
)

// cutNewestSegmentAfter keeps the first keep(total) records of the newest
// segment and drops the rest at a frame boundary: the medium a kill -9 leaves
// when it lands part-way through a chunk (each record is one write, so a kill
// between two appends leaves whole records only). It returns how many records
// stayed and how many the segment held before the cut.
func (r *rig) cutNewestSegmentAfter(t *testing.T, keep func(total int) int) (kept, total int) {
	t.Helper()
	files, _, err := segment.ListSegments(r.segDir)
	require.NoError(t, err)
	newest := files[len(files)-1]
	res, err := segment.ScanFile(newest.Path, segment.ScanOptions{Key: testKey, ExpectPeerID: testPeerID})
	require.NoError(t, err)
	total = len(res.Records)
	kept = keep(total)
	require.Positive(t, kept, "at least one record of the run stays on the medium")
	require.Less(t, kept, total, "at least one record of the run is lost")
	size := int64(segment.HeaderSize)
	for _, rec := range res.Records[:kept] {
		size += int64(segment.RecordHeaderSize + len(rec.Payload))
	}
	require.NoError(t, os.Truncate(newest.Path, size))
	return kept, total
}

// segmentOf returns the segment number the event is in; it must be on the
// medium exactly once.
func (m medium) segmentOf(t *testing.T, id string) uint64 {
	t.Helper()
	at := m.find(id)
	require.Len(t, at, 1, "event %s is on the medium exactly once", id)
	return at[0].segment
}

// TestPublisher_ReleaseRunKilledMidChunk_RestartAppendsRestOfRunInSameSegment
// pins the one exception to "every release run starts a fresh segment"
// (FR-21 §6.2, design r3 section 2): the recorded run a kill left part-way
// is resumed in the segment that already holds its first records, so the run
// is never split across two segments. The next run, a new one, still starts a
// fresh segment.
func TestPublisher_ReleaseRunKilledMidChunk_RestartAppendsRestOfRunInSameSegment(t *testing.T) {
	b := newHeldBacklog(t, 1)
	require.Equal(t, 1, b.commits, "the kill hit the first release commit")
	kept, chunk := b.r.cutNewestSegmentAfter(t, func(total int) int { return total / 2 })
	require.Greater(t, len(b.h.e), chunk, "the backlog is longer than the recorded chunk")

	p := b.r.restart(t, b.cfg)
	b.r.converge(t, p)
	require.False(t, p.Diverged())
	b.r.requireReleasedOnceAfter(t, b.h.tc, b.h.e)

	m := b.r.medium(t)
	runSeg := m.segmentOf(t, b.h.e[0])
	for i := 0; i < chunk; i++ {
		require.Equal(t, runSeg, m.segmentOf(t, b.h.e[i]),
			"edit %d of the resumed run (the first %d were on the medium at the kill) is in the segment of the run", i+1, kept)
	}
	require.NotEqual(t, runSeg, m.segmentOf(t, b.h.e[chunk]), "the next run starts a fresh segment")

	next := b.r.restart(t, b.cfg)
	b.r.converge(t, next)
	require.False(t, next.Diverged(), "the next start's tail check finds the newest segment in journal order")
}
