// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/publisher"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// TestPublishPending_MediumAheadByTheBatchLimit_AdoptedAndOneMoreRefused is
// FR-21 §6.2a item 1: the crash-resume gap is bounded by the lower of 4096
// and the publisher's batch limit, and a gap over it is refused as
// RELAY_PEER_ID_CONFLICT with the cursor and the medium untouched.
func TestPublishPending_MediumAheadByTheBatchLimit_AdoptedAndOneMoreRefused(t *testing.T) {
	tests := []struct {
		name  string
		gap   int
		limit int // the resuming publisher's BatchLimit; 0 takes the default 500
		adopt bool
	}{
		{"default_limit_gap_equal_is_adopted", 500, 0, true},
		{"default_limit_gap_plus_one_is_refused", 501, 0, false},
		{"default_limit_gap_4096_is_refused", segment.MaxAheadRecords, 0, false},
		{"custom_limit_gap_equal_is_adopted", 3, 3, true},
		{"custom_limit_gap_plus_one_is_refused", 4, 3, false},
		{"limit_above_max_caps_at_max_adopted", segment.MaxAheadRecords, 5000, true},
		{"limit_above_max_caps_at_max_refused", segment.MaxAheadRecords + 1, 5000, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeJournal{pos: sqlite.RelayPushPosition{PubEpoch: 1, NextRS: 1}}
			for i := 1; i <= tt.gap; i++ {
				fake.rows = append(fake.rows, fakeRow(int64(i), fmt.Sprintf("e%d", i)))
			}
			cfg := fakeConfig(t, fake)
			cfg.BatchLimit = tt.gap // one tick lays the whole run on the medium
			p, err := publisher.New(cfg)
			require.NoError(t, err)
			n, err := p.PublishPending(context.Background())
			require.NoError(t, err)
			require.Equal(t, tt.gap, n)
			onMedium := mediumEventIDs(t, cfg.SegmentsDir)
			require.Len(t, onMedium, tt.gap)

			// The kill -9 between the append and the cursor advance.
			fake.pos = sqlite.RelayPushPosition{Seq: 0, PubEpoch: 1, NextRS: 1}
			cfg.BatchLimit = tt.limit
			p2, err := publisher.New(cfg)
			require.NoError(t, err)
			_, err = p2.PublishPending(context.Background())
			if tt.adopt {
				require.NoError(t, err)
				require.Equal(t, int64(tt.gap), fake.pos.Seq, "the cursor fast-forwards over the adopted run")
				require.Equal(t, uint64(tt.gap)+1, fake.pos.NextRS)
			} else {
				require.ErrorIs(t, err, segment.ErrPeerIDConflict)
				require.Equal(t, "RELAY_PEER_ID_CONFLICT", segment.CodeOf(err))
				require.Equal(t, sqlite.RelayPushPosition{Seq: 0, PubEpoch: 1, NextRS: 1}, fake.pos,
					"a refusal leaves the cursor alone")
			}
			require.Equal(t, onMedium, mediumEventIDs(t, cfg.SegmentsDir), "the medium holds every event exactly once")
		})
	}
}
