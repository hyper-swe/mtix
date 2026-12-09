// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build faultinject && !windows

package faultinject

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/stretchr/testify/require"
)

// TestRelayKill9DuringSegmentCreation_NextTickPublishesEveryEventOnce
// SIGKILLs a real `mtix sync relay tick` once its third segment file exists,
// then leaves that newest file cut inside its header at several lengths, which
// is what a kill between creation and the header write leaves (FR-21 5.5). The
// next tick must publish, advance published_rs, and put every committed event
// on the medium and into the reader exactly once (MTIX-64.13, MTIX-64.9.3).
// The cut -1 case keeps whatever the real kill left.
func TestRelayKill9DuringSegmentCreation_NextTickPublishesEveryEventOnce(t *testing.T) {
	landed := 0
	for _, cut := range []int{-1, 0, 1, segment.HeaderSize - 1} {
		t.Run("header_cut_"+strconv.Itoa(cut), func(t *testing.T) {
			rig := newRelayRig(t, killEvents)
			killed := killAfter(t, rig.writer, func() bool { return fileExists(rig.segPath(3)) },
				"sync", "relay", "tick")
			if killed && cutNewestSegment(t, rig, 3, cut) {
				landed++
			}
			tickOut := rig.writer.run(t, "sync", "relay", "tick")
			require.Equal(t, uint64(killEvents), publishedRS(t, rig.writer), "restart tick output:\n%s", tickOut)
			ids := publishedEventIDs(t, rig)
			require.Len(t, ids, killEvents, "every committed event is on the medium exactly once: %v", ids)

			out := string(rig.reader.run(t, "sync", "relay", "tick"))
			require.NotContains(t, out, "stalled", "reader stalled:\n%s", out)
			require.Equal(t, uint64(killEvents), readerPosition(t, rig.reader).RS)
			require.ElementsMatch(t, wantEventTitles(killEvents), readerTitles(t, rig.reader))
		})
	}
	require.Positive(t, landed, "no staged kill landed on segment 3 in any subtest")
}

// cutNewestSegment cuts segment no to cut bytes when it is still the newest
// file, so the cut stands in for a kill inside its header. It reports whether
// the file was cut; a negative cut leaves the file as the kill left it.
func cutNewestSegment(t *testing.T, rig relayRig, no uint64, cut int) bool {
	t.Helper()
	path := rig.segPath(no)
	if fileExists(rig.segPath(no + 1)) {
		return false // the publisher had already moved on; this file is sealed
	}
	if cut < 0 {
		return true
	}
	if fileSize(path) <= int64(cut) {
		return true // the real kill already left it that short
	}
	require.NoError(t, os.Truncate(path, int64(cut)))
	return true
}

// publishedEventIDs returns the distinct event ids on the writer's medium and
// requires that no relay sequence repeats and none is missing. A segment with
// a torn tail contributes its whole records only.
func publishedEventIDs(t *testing.T, rig relayRig) map[string]uint64 {
	t.Helper()
	segs, _, err := segment.ListSegments(rig.segments)
	require.NoError(t, err)
	ids := map[string]uint64{}
	nextRS := uint64(1)
	for i, file := range segs {
		res, err := segment.ScanFile(file.Path, segment.ScanOptions{
			Sealed: i < len(segs)-1, TolerateTornTail: true,
		})
		require.NoError(t, err, "segment %s", file.Name)
		for _, rec := range res.Records {
			require.Equal(t, nextRS, rec.RS, "relay sequences are contiguous across segments")
			nextRS++
			var e struct {
				EventID string `json:"event_id"`
			}
			require.NoError(t, json.Unmarshal(rec.Payload, &e))
			require.NotEmpty(t, e.EventID)
			ids[e.EventID] = rec.RS
		}
	}
	require.Equal(t, uint64(len(ids)+1), nextRS, "an event is published once")
	return ids
}
