// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build faultinject && !windows

package faultinject

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/stretchr/testify/require"
)

const killEvents = 6

// publishKillEvents is the number of events a publish-kill rig ends with: one
// published before the kill, two created while the publisher is down.
const publishKillEvents = 3

// TestRelayKill9DuringPublish_RestartRecoversTornSealAndReaderConverges
// SIGKILLs a real `mtix sync relay tick` once the first segment holds its whole
// record, leaves a torn final frame of several sizes on it (FR-21 5.5), creates
// more events while the publisher is down, restarts it, and requires the reader
// to reconcile the torn seal and converge on every event through the real
// status command (MTIX-64.9.3, FR-21 section 11). The kill point is fixed by
// the segment's size, so it can never land inside a segment header, and the
// restart always rotates past the tear, so every torn case reaches
// ExplainsTornSeal.
func TestRelayKill9DuringPublish_RestartRecoversTornSealAndReaderConverges(t *testing.T) {
	landed := 0
	tornSizes := []int{0, 1, segment.RecordHeaderSize - 1, segment.RecordHeaderSize + 3}
	for _, tornBytes := range tornSizes {
		t.Run("after_first_record/torn_"+strconv.Itoa(tornBytes), func(t *testing.T) {
			rig := newRelayRig(t, 1)
			holdsRecord := func() bool { return fileSize(rig.segPath(1)) >= segment.HeaderSize+segment.RecordHeaderSize+3 }
			if killAfter(t, rig.writer, holdsRecord, "sync", "relay", "tick") {
				landed++
			}
			require.GreaterOrEqual(t, fileSize(rig.segPath(1)), int64(segment.HeaderSize+segment.RecordHeaderSize+3), "the staged kill must leave a whole record")
			if tornBytes > 0 {
				appendTornFrame(t, rig.segPath(1), tornBytes)
			}
			// Events made while the publisher is down; a relay-only peer refuses
			// root creates (MTIX-289.1.1), so they are children of the root.
			for i := 1; i < publishKillEvents; i++ {
				rig.writer.run(t, "create", fmt.Sprintf("event-%d", i), "--under", "FI-1")
			}
			// Restart: the publisher resumes from its durable cursor, sealing over any tear.
			tickOut := rig.writer.run(t, "sync", "relay", "tick")
			require.Equal(t, uint64(publishKillEvents), publishedRS(t, rig.writer), "restart tick output:\n%s", tickOut)
			if tornBytes > 0 {
				assertExplainedSeal(t, rig.segments, relayWriterID)
			}
			assertReaderReconciles(t, rig, tornBytes > 0)
		})
	}
	t.Run("kill_inside_new_segment_header", func(t *testing.T) {
		t.Skip("MTIX-64.13: a kill inside a new segment's header leaves a file the writer cannot reopen " +
			"(segment header is not fully written); asserted once that defect is fixed")
	})
	require.Positive(t, landed, "no staged kill landed on a live publisher in any subtest")
}

// assertReaderReconciles ticks the reader and requires it to converge on every
// publish-kill event. The reconciliation itself is visible in this build only
// as the reader's "reconciled torn seal" warning on stderr: `sync relay status
// --json` and `sync doctor` carry no torn-seal field (filed as MTIX-64.14), so
// the strongest status proxy is asserted too: the ingested segment moved past
// the torn one to the last segment, with no stall code.
func assertReaderReconciles(t *testing.T, rig relayRig, torn bool) {
	t.Helper()
	out := string(rig.reader.run(t, "sync", "relay", "tick"))
	require.NotContains(t, out, "stalled", "reader stalled after torn seal:\n%s", out)
	if torn {
		require.Contains(t, out, "reconciled torn seal", "the reader must report the reconciliation:\n%s", out)
	}
	pos := readerPosition(t, rig.reader)
	require.Equal(t, uint64(publishKillEvents), pos.RS)
	require.Equal(t, uint64(publishKillEvents), pos.Segment, "ingested segment must move past the torn one")
	require.Empty(t, pos.StallCode)
	doc, _ := runMtix(rig.reader.project, rig.reader.env, "sync", "doctor")
	require.NotContains(t, string(doc), "have a hole in their stream", "doctor continuity must see no hole:\n%s", doc)
	require.ElementsMatch(t, wantEventTitles(publishKillEvents), readerTitles(t, rig.reader))
}

// TestRelayKill9DuringPublish_TornTailOnSealedSegmentIsExplainedBySuccessor
// leaves the crash residue of a mid-append kill (a frame prefix) on a segment
// that a later segment already follows, as a restarted publisher that sealed
// over a torn tail does. The successor explains the tear, so the reader must
// not stall and must converge (FR-21 5.5, ExplainsTornSeal, MTIX-64.9.3).
func TestRelayKill9DuringPublish_TornTailOnSealedSegmentIsExplainedBySuccessor(t *testing.T) {
	for _, tornBytes := range []int{1, segment.RecordHeaderSize - 1, segment.RecordHeaderSize + 3} {
		t.Run("torn_"+strconv.Itoa(tornBytes), func(t *testing.T) {
			rig := newRelayRig(t, killEvents)
			rig.writer.run(t, "sync", "relay", "tick")
			sealed := rig.segPath(2)
			require.True(t, fileExists(rig.segPath(3)), "segment 2 must be followed by a successor")
			appendTornFrame(t, sealed, tornBytes)
			out := rig.reader.run(t, "sync", "relay", "tick")
			require.NotContains(t, string(out), "stalled", "an explained torn seal must not stall:\n%s", out)
			require.Equal(t, uint64(killEvents), readerPosition(t, rig.reader).RS)
			require.ElementsMatch(t, wantEventTitles(killEvents), readerTitles(t, rig.reader))
		})
	}
}

// appendTornFrame appends the first n bytes of the real record frame in the
// segment at path to it, which is what a crash mid-append leaves behind
// (FR-21 5.5). The injected bytes are a prefix of a genuine frame so the
// tail is one incomplete frame, never a verifiable record.
func appendTornFrame(t *testing.T, path string, n int) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(data), segment.HeaderSize+n, "segment holds no frame prefix of %d bytes", n)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	require.NoError(t, err)
	_, writeErr := f.Write(data[segment.HeaderSize : segment.HeaderSize+n])
	require.NoError(t, f.Close())
	require.NoError(t, writeErr)
}

// TestRelayKill9DuringIngest_RestartAppliesExactlyOnce SIGKILLs a real reader
// tick at staged points of ingest, restarts it and requires every event to be
// applied exactly once with the cursor at the end of the stream (FR-21 5.6,
// MTIX-64.9.3, FR-21 section 11).
func TestRelayKill9DuringIngest_RestartAppliesExactlyOnce(t *testing.T) {
	stages := []struct {
		name  string
		ready func(r relayRig, walBase int64) bool
	}{
		{"immediately", nil},
		{"store write observed", func(r relayRig, base int64) bool {
			return fileSize(filepath.Join(r.reader.project, ".mtix", "data", "mtix.db-wal")) > base
		}},
	}
	for _, st := range stages {
		t.Run(st.name, func(t *testing.T) {
			rig := newRelayRig(t, killEvents)
			rig.writer.run(t, "sync", "relay", "tick")
			base := fileSize(filepath.Join(rig.reader.project, ".mtix", "data", "mtix.db-wal"))
			var ready func() bool
			if st.ready != nil {
				ready = func() bool { return st.ready(rig, base) }
			}
			killAfter(t, rig.reader, ready, "sync", "relay", "tick")
			rig.reader.run(t, "sync", "relay", "tick")
			// A second restart must be a no-op: nothing applies twice.
			again := rig.reader.run(t, "sync", "relay", "tick")
			require.Contains(t, string(again), "applied 0")
			require.Equal(t, uint64(killEvents), readerPosition(t, rig.reader).RS)
			require.ElementsMatch(t, wantEventTitles(killEvents), readerTitles(t, rig.reader))
		})
	}
}

// fileSize is the size of path, or zero when absent.
func fileSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}
