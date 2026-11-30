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

// TestAheadBound_BatchLimit_ReturnsTheLowerOfTheLimitAndMax pins the
// adoption bound of FR-21 §6.2a item 1: min(MaxAheadRecords, batch
// limit), and a limit of zero or below never widens it.
func TestAheadBound_BatchLimit_ReturnsTheLowerOfTheLimitAndMax(t *testing.T) {
	tests := []struct {
		name  string
		limit int
		want  uint64
	}{
		{"default_500", 500, 500},
		{"custom_low", 7, 7},
		{"one", 1, 1},
		{"equal_to_max", segment.MaxAheadRecords, segment.MaxAheadRecords},
		{"above_max_caps_at_max", segment.MaxAheadRecords + 1, segment.MaxAheadRecords},
		{"far_above_max_caps_at_max", 1 << 30, segment.MaxAheadRecords},
		{"zero_fails_closed", 0, 1},
		{"negative_fails_closed", -5, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, segment.AheadBound(tt.limit))
		})
	}
}

// TestWriter_AheadAdoption_GapOverTheLimit_IsRefusedBeforeAnyRead lays out
// a medium whose earlier segment cannot be scanned. A gap inside the limit
// reaches that segment and fails with its own cause; a gap one over the
// limit must be refused as a conflict without the segment being read.
func TestWriter_AheadAdoption_GapOverTheLimit_IsRefusedBeforeAnyRead(t *testing.T) {
	build := func(t *testing.T) string {
		dir := t.TempDir()
		craftSegment(t, dir, 1, 1, 1, 2) // rs 1, 2
		craftSegment(t, dir, 2, 3, 1, 4) // rs 3..6, the medium continues at 7
		b, err := os.ReadFile(filepath.Join(dir, segment.FileName(1)))
		require.NoError(t, err)
		b[0] ^= 0xff // break the segment magic: reading it is a hard scan failure
		require.NoError(t, os.WriteFile(filepath.Join(dir, segment.FileName(1)), b, 0o600))
		return dir
	}
	open := func(dir string, limit int) error {
		cfg := writerConfig(dir)
		cfg.NextRS = 2 // gap of 5: rs 2..6
		cfg.BatchLimit = limit
		cfg.AdoptAhead = func([]segment.Record) error { return nil }
		_, err := segment.NewWriter(cfg)
		return err
	}
	inside := open(build(t), 5)
	require.Error(t, inside)
	require.NotErrorIs(t, inside, segment.ErrPeerIDConflict, "inside the limit the writer reads, and the read fails")

	over := open(build(t), 4)
	require.ErrorIs(t, over, segment.ErrPeerIDConflict)
	require.Contains(t, over.Error(), "the medium continues at rs 7")
}

// TestWriter_AheadAdoption_BatchLimitBoundsTheGap shows the writer adopts
// a gap equal to the batch limit and refuses one record more before
// reading it: the hook is not called, the medium is untouched and the
// writer is not opened (so the caller's cursor cannot move).
func TestWriter_AheadAdoption_BatchLimitBoundsTheGap(t *testing.T) {
	tests := []struct {
		name  string
		limit int
		gap   int
		adopt bool
	}{
		{"default_limit_gap_equal_is_adopted", 500, 500, true},
		{"default_limit_gap_plus_one_is_refused", 500, 501, false},
		{"custom_limit_gap_equal_is_adopted", 3, 3, true},
		{"custom_limit_gap_plus_one_is_refused", 3, 4, false},
		{"max_gap_refused_when_the_limit_is_lower", 500, segment.MaxAheadRecords, false},
		{"limit_above_max_still_adopts_max", segment.MaxAheadRecords + 100, segment.MaxAheadRecords, true},
		{"limit_above_max_still_refuses_max_plus_one", segment.MaxAheadRecords + 100, segment.MaxAheadRecords + 1, false},
		{"zero_limit_refuses_a_gap_of_two", 0, 2, false},
		{"negative_limit_refuses_a_gap_of_two", -1, 2, false},
		{"zero_limit_fails_closed_to_one", 0, 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			craftSegment(t, dir, 1, 1, 1, tt.gap)
			path := filepath.Join(dir, segment.FileName(1))
			before, err := os.ReadFile(path)
			require.NoError(t, err)

			calls, seen := 0, 0
			cfg := writerConfig(dir)
			cfg.NextRS = 1
			cfg.BatchLimit = tt.limit
			cfg.AdoptAhead = func(ahead []segment.Record) error {
				calls++
				seen = len(ahead)
				return nil
			}
			w, err := segment.NewWriter(cfg)
			if tt.adopt {
				require.NoError(t, err)
				require.Equal(t, 1, calls)
				require.Equal(t, tt.gap, seen)
				require.Equal(t, uint64(tt.gap)+1, w.NextRS())
				require.NoError(t, w.Close())
				return
			}
			require.ErrorIs(t, err, segment.ErrPeerIDConflict)
			require.Equal(t, "RELAY_PEER_ID_CONFLICT", segment.CodeOf(err))
			require.Contains(t, err.Error(),
				fmt.Sprintf("cursor expects rs 1, the medium continues at rs %d", tt.gap+1))
			require.Zero(t, calls, "a gap over the bound is refused unread")
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, before, after, "a refusal writes nothing")
		})
	}
}
