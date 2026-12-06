// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build faultinject && !windows

package faultinject

import (
	"os"
	"regexp"
	"strconv"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/stretchr/testify/require"
)

const damageEvents = 4

// restoreFile puts original bytes back, as an operator restoring the file from
// a backup of the relay medium would (MTIX-64.9.3).
func restoreFile(t *testing.T, path string, original []byte) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, original, 0o600))
}

// truncateOffsets lists real truncation points for a file of size bytes: the
// fixed offsets given, two seeded interior offsets drawn from the salted
// stream, and one byte short of the end. Every offset appears once, so no
// truncation runs twice (FR-21 5.4, MTIX-64.9.3).
func truncateOffsets(t *testing.T, size int, fixed []int, salt int64) []int {
	t.Helper()
	rng := relaySeededRand(t, salt)
	span := size - segment.HeaderSize - 2
	require.Positive(t, span, "segment of %d bytes has no record interior", size)
	seen := map[int]bool{size - 1: true}
	offs := make([]int, 0, len(fixed)+3)
	for _, off := range fixed {
		require.False(t, seen[off], "duplicate fixed offset %d", off)
		seen[off] = true
		offs = append(offs, off)
	}
	for len(offs) < len(fixed)+2 {
		off := segment.HeaderSize + 1 + rng.Intn(span)
		if !seen[off] {
			seen[off] = true
			offs = append(offs, off)
		}
	}
	return append(offs, size-1)
}

// sealedStallVerdict is the code and reason pattern of the user-facing stall
// line for sealed segment 2 cut at off. A cut inside the header and a
// header-only file name the segment on the line; a mid-frame cut does not.
// FINDING (MTIX-64.9.3 lane 245): the mid-frame stall line reads "sealed
// segment ends mid-frame after rs 1 (frame incomplete)" with no segment number;
// the number appears only in the slog line (segment=2), so the pattern asserts
// the reason text there.
func sealedStallVerdict(off int) (code, reason string) {
	switch {
	case off < segment.HeaderSize:
		return segment.CodeSegmentCorrupt, `sealed segment 2 has only \d+ header bytes`
	case off == segment.HeaderSize:
		return segment.CodeGap, `segment 3 starts at rs 3, expected 2`
	default:
		return segment.CodeSegmentCorrupt, `sealed segment ends mid-frame after rs 1`
	}
}

// TestRelayTruncatedSegmentOnDisk_ReaderStallsLoudlyNamedError truncates the
// tail of a sealed segment and of the active segment of a real relay at several
// offsets. A sealed segment must stall the reader loudly with a named code and
// the segment, applying nothing past it; the active tail is tolerated and the
// reader converges once the tail is whole (FR-21 5.4, MTIX-64.9.3).
func TestRelayTruncatedSegmentOnDisk_ReaderStallsLoudlyNamedError(t *testing.T) {
	rig := newRelayRig(t, damageEvents)
	rig.writer.run(t, "sync", "relay", "tick")
	sealed, err := os.ReadFile(rig.segPath(2))
	require.NoError(t, err)
	active, err := os.ReadFile(rig.segPath(damageEvents))
	require.NoError(t, err)

	sealedFixed := []int{segment.HeaderSize - 1, segment.HeaderSize, segment.HeaderSize + 1}
	for _, off := range truncateOffsets(t, len(sealed), sealedFixed, 0) {
		t.Run("sealed/at_"+strconv.Itoa(off), func(t *testing.T) {
			reader := newRelayPeer(t, relayReaderID)
			reader.run(t, "config", "set", "sync.relay.dir", rig.dir)
			require.NoError(t, os.Truncate(rig.segPath(2), int64(off)))
			t.Cleanup(func() { restoreFile(t, rig.segPath(2), sealed) })
			out := string(reader.run(t, "sync", "relay", "tick"))
			wantCode, wantReason := sealedStallVerdict(off)
			// The user-facing stall line (not the slog line, which also carries
			// segment=N) must carry the code and the reason.
			stall := regexp.MustCompile(`(?m)^stalled on ` + relayWriterID + ` \(` + wantCode + `\): .*` + wantReason)
			require.Regexp(t, stall, out, "seed offset %d: stall line must carry the code and reason:\n%s", off, out)
			require.Equal(t, uint64(1), readerPosition(t, reader).RS, "nothing past the damage may apply")
			require.ElementsMatch(t, []string{"event-0"}, readerTitles(t, reader))
			restoreFile(t, rig.segPath(2), sealed)
			reader.run(t, "sync", "relay", "tick")
			require.Equal(t, uint64(damageEvents), readerPosition(t, reader).RS)
			require.ElementsMatch(t, wantEventTitles(damageEvents), readerTitles(t, reader))
		})
	}
	// Active offsets start at the header size: an active segment cut inside its
	// own header stalls without a code today, tracked as MTIX-64.9.6.
	// Its offsets are its own: the header boundary, a whole record header and a
	// separately seeded interior, none repeating a sealed offset's role.
	activeFixed := []int{segment.HeaderSize, segment.HeaderSize + segment.RecordHeaderSize}
	for _, off := range truncateOffsets(t, len(active), activeFixed, 1) {
		t.Run("active/at_"+strconv.Itoa(off), func(t *testing.T) {
			reader := newRelayPeer(t, relayReaderID)
			reader.run(t, "config", "set", "sync.relay.dir", rig.dir)
			require.NoError(t, os.Truncate(rig.segPath(damageEvents), int64(off)))
			t.Cleanup(func() { restoreFile(t, rig.segPath(damageEvents), active) })
			out := string(reader.run(t, "sync", "relay", "tick"))
			require.NotContains(t, out, "stalled", "active tail must be tolerated:\n%s", out)
			require.ElementsMatch(t, wantEventTitles(damageEvents-1), readerTitles(t, reader))
			restoreFile(t, rig.segPath(damageEvents), active)
			reader.run(t, "sync", "relay", "tick")
			require.ElementsMatch(t, wantEventTitles(damageEvents), readerTitles(t, reader))
		})
	}
}

// TestRelayStaleDirectory_OldListingDoesNotSkipGap models a stale mirror of the
// relay directory: a newer segment is missing or replaced by an older copy
// while later segments are present. The reader must stall on the hole, never
// skip to the later segments, and converge once the true file is back
// (FR-21 5.4, MTIX-64.9.3).
func TestRelayStaleDirectory_OldListingDoesNotSkipGap(t *testing.T) {
	rig := newRelayRig(t, damageEvents)
	rig.writer.run(t, "sync", "relay", "tick")
	newer, err := os.ReadFile(rig.segPath(3))
	require.NoError(t, err)
	older, err := os.ReadFile(rig.segPath(2))
	require.NoError(t, err)

	cases := []struct {
		name   string
		mutate func(t *testing.T)
		code   string
	}{
		{"segment missing from stale listing", func(t *testing.T) {
			require.NoError(t, os.Remove(rig.segPath(3)))
		}, segment.CodeGap},
		{"segment replaced by older copy", func(t *testing.T) {
			restoreFile(t, rig.segPath(3), older)
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := newRelayPeer(t, relayReaderID)
			reader.run(t, "config", "set", "sync.relay.dir", rig.dir)
			tc.mutate(t)
			t.Cleanup(func() { restoreFile(t, rig.segPath(3), newer) })
			out := string(reader.run(t, "sync", "relay", "tick"))
			require.Contains(t, out, "stalled on "+relayWriterID, "the hole must stall loudly:\n%s", out)
			if tc.code != "" {
				require.Contains(t, out, tc.code, "stall must carry a named code:\n%s", out)
				// The doctor's continuity walk (ingest.FindGaps) must see the same hole;
				// a failing row exits non-zero, so only the text is asserted.
				doc, _ := runMtix(reader.project, reader.env, "sync", "doctor")
				require.Contains(t, string(doc), "have a hole in their stream", "doctor must report the hole:\n%s", doc)
			}
			require.Equal(t, uint64(2), readerPosition(t, reader).RS, "reader must stop at the hole")
			require.ElementsMatch(t, wantEventTitles(2), readerTitles(t, reader), "segment 4 must not apply past the hole")
			restoreFile(t, rig.segPath(3), newer)
			reader.run(t, "sync", "relay", "tick")
			require.Equal(t, uint64(damageEvents), readerPosition(t, reader).RS)
			require.ElementsMatch(t, wantEventTitles(damageEvents), readerTitles(t, reader))
		})
	}
}
