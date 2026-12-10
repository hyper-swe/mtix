// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package benchmarks

import (
	"context"
	"encoding/binary"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// walState is the part of a SQLite write-ahead log the commit counter needs.
type walState struct {
	salt    [2]uint32
	commits int
}

// readWALCommits counts the commit frames (a nonzero "database size after
// commit" field) whose salts match the log header, so frames left over from an
// earlier checkpoint cycle are not counted. Each commit frame is one
// synchronous=FULL commit, so the count is the number of fsync-bearing commits.
func readWALCommits(tb testing.TB, path string) walState {
	tb.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- a test-owned temp path.
	require.NoError(tb, err)
	require.GreaterOrEqual(tb, len(data), 32, "wal header missing: the store must run in WAL mode")
	pageSize := int(binary.BigEndian.Uint32(data[8:12]))
	st := walState{salt: [2]uint32{binary.BigEndian.Uint32(data[16:20]), binary.BigEndian.Uint32(data[20:24])}}
	frame := 24 + pageSize
	for off := 32; off+frame <= len(data); off += frame {
		h := data[off : off+24]
		if binary.BigEndian.Uint32(h[8:12]) != st.salt[0] || binary.BigEndian.Uint32(h[12:16]) != st.salt[1] {
			break
		}
		if binary.BigEndian.Uint32(h[4:8]) != 0 {
			st.commits++
		}
	}
	return st
}

// commitsDuring runs op and returns how many store commits it made.
func commitsDuring(tb testing.TB, r *relayRig, op func()) int {
	tb.Helper()
	before := readWALCommits(tb, r.dbPath+"-wal")
	op()
	after := readWALCommits(tb, r.dbPath+"-wal")
	require.Equal(tb, before.salt, after.salt, "the WAL restarted during the run, so the commit count is unreliable")
	require.GreaterOrEqual(tb, after.commits, before.commits)
	return after.commits - before.commits
}

// TestRelayPublishReference_MakesTheSameCommitsAsThePublisher pins MTIX-112.17.16.37.2.8.
// The publisher must mark framing durably before it appends (MTIX-289), so a
// fresh batch costs the mark commit plus the cursor-advance commit. The frozen
// reference must make the same two commits, or the paired ratio measures that
// commit instead of a regression (benchmarks/README.md).
func TestRelayPublishReference_MakesTheSameCommitsAsThePublisher(t *testing.T) {
	ctx := context.Background()
	reference, candidate := newFullRelayRig(t), newFullRelayRig(t)
	p := candidate.publisher(t)

	var refN, candN int
	refCommits := commitsDuring(t, reference, func() {
		var err error
		refN, err = publishRelayReference(ctx, reference)
		require.NoError(t, err)
	})
	candCommits := commitsDuring(t, candidate, func() {
		var err error
		candN, err = p.PublishPending(ctx)
		require.NoError(t, err)
	})
	require.Equal(t, 200, refN)
	require.Equal(t, 200, candN)
	t.Logf("commits per fresh 200-event batch: reference=%d candidate=%d", refCommits, candCommits)
	require.Equal(t, 2, candCommits, "the publisher makes the framing-mark commit and the cursor commit")
	require.Equal(t, candCommits, refCommits, "the frozen reference must make the same commits as the publisher")
}
