// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package segment_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/stretchr/testify/require"
)

// TestWriter_IncompleteHeaderWithMediumAheadOfCursor_IsRecovered covers the
// crash that lands both windows at once (MTIX-64.13): the append reached the
// medium but the cursor advance did not (FR-21 6.2), and the kill also fell
// inside the next segment's header. The newest segment holds no record, so
// reading the records past the cursor must skip it, the caller must be shown
// exactly the committed records, and the file is replaced under its number.
func TestWriter_IncompleteHeaderWithMediumAheadOfCursor_IsRecovered(t *testing.T) {
	for _, cut := range []int{0, 1, segment.HeaderSize - 1} {
		t.Run(fmt.Sprintf("cut_%d", cut), func(t *testing.T) {
			dir := t.TempDir()
			firstBytes := publishTwoThenCrashSegment(t, dir, cut)

			var seen []string
			cfg := writerConfig(dir)
			cfg.NextRS = 2 // the durable cursor stops before rs 2, which is on the medium
			cfg.AdoptAhead = adoptIf(&seen, "2:two")
			w, err := segment.NewWriter(cfg)
			require.NoError(t, err)
			require.Equal(t, []string{"2:two"}, seen, "the caller vouches for exactly the committed record")
			require.Equal(t, uint64(2), w.SegmentNo())
			require.Equal(t, uint64(3), w.NextRS())
			rs, err := w.Append([]byte("three"))
			require.NoError(t, err)
			require.Equal(t, uint64(3), rs)
			require.NoError(t, w.Close())

			payloads, headers := readSegments(t, dir, testKey)
			require.Equal(t, []string{"one", "two", "three"}, payloads, "no record is lost or duplicated")
			require.Len(t, headers, 2)
			after, err := os.ReadFile(filepath.Join(dir, segment.FileName(1)))
			require.NoError(t, err)
			require.Equal(t, firstBytes, after, "a segment holding records is never touched")
		})
	}
}

// TestWriter_IncompleteHeaderWithMediumAheadOfCursor_VerifierStillRefuses
// proves recovery keeps the FR-21 5.2 refusal: skipping the unpublished file
// never lets a verifier see records that are not on the medium.
func TestWriter_IncompleteHeaderWithMediumAheadOfCursor_VerifierStillRefuses(t *testing.T) {
	dir := t.TempDir()
	publishTwoThenCrashSegment(t, dir, 1)
	cfg := writerConfig(dir)
	cfg.NextRS = 2
	cfg.AdoptAhead = func([]segment.Record) error {
		return fmt.Errorf("%w: not the journal's next events", segment.ErrAheadMismatch)
	}
	_, err := segment.NewWriter(cfg)
	require.ErrorIs(t, err, segment.ErrPeerIDConflict)
}
