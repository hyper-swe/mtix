// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSameSecondBatchKey_Pairs_KeysByProjectParentAndInstant verifies the
// batch of a pair is its project, parent and creation instant, read as an
// instant (the same moment in two zones is one key), and that a pair with a
// missing, unreadable or unequal time has none (MTIX-95.31.19.15).
func TestSameSecondBatchKey_Pairs_KeysByProjectParentAndInstant(t *testing.T) {
	const base = "2026-09-24T08:00:00Z"
	baseKey, ok := sameSecondBatchKey("REC", "", base, base)
	require.True(t, ok)
	tests := []struct {
		name            string
		project, parent string
		local, file     string
		wantOK, wantEq  bool
	}{
		{"the same instant in another zone", "REC", "", "2026-09-24T10:00:00+02:00", base, true, true},
		{"fractions of one second differ", "REC", "", "2026-09-24T08:00:00.5Z", "2026-09-24T08:00:00.5Z", true, false},
		{"another parent", "REC", "REC-1", base, base, true, false},
		{"another project", "OTH", "", base, base, true, false},
		{"another second", "REC", "", "2026-09-24T08:00:01Z", base, false, false},
		{"a missing time", "REC", "", "", base, false, false},
		{"two unreadable times, one text", "REC", "", "last week", "last week", true, false},
		{"two unreadable times, two texts", "REC", "", "last week", "yesterday", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key, ok := sameSecondBatchKey(tt.project, tt.parent, tt.local, tt.file)
			assert.Equal(t, tt.wantOK, ok)
			if tt.wantOK {
				assert.Equal(t, tt.wantEq, key == baseKey)
			}
		})
	}
}

// TestSwapSuspect_TitlesAndBatchSize_FlagsOnlyADifferingPairBesideAnother
// verifies the one rule: a pair is flagged only when its titles differ and
// its batch holds at least two such pairs (MTIX-95.31.19.15).
func TestSwapSuspect_TitlesAndBatchSize_FlagsOnlyADifferingPairBesideAnother(t *testing.T) {
	tests := []struct {
		name         string
		titlesDiffer bool
		batch        int
		want         bool
	}{
		{"alone in its second, retitled", true, 1, false},
		{"two retitled in one second", true, 2, true},
		{"five retitled in one second", true, 5, true},
		{"one title, in a batch of swaps", false, 2, false},
		{"one title, alone", false, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, swapSuspect(tt.titlesDiffer, tt.batch))
		})
	}
}

// TestRefuseSameSecondSwaps_Pairs_NamesAtMostTwentyAndCountsTheRest verifies
// no pair is no refusal, and that the refusal names each pair with both
// titles, bounds the list, and counts every pair (MTIX-95.31.19.15).
func TestRefuseSameSecondSwaps_Pairs_NamesAtMostTwentyAndCountsTheRest(t *testing.T) {
	require.NoError(t, refuseSameSecondSwaps(nil))

	var pairs []sameSecondPair
	for i := 1; i <= 23; i++ {
		pairs = append(pairs, sameSecondPair{id: fmt.Sprintf("REC-%d", i),
			localTitle: fmt.Sprintf("mine %d", i), fileTitle: fmt.Sprintf("theirs %d", i)})
	}
	err := refuseSameSecondSwaps(pairs)

	require.ErrorIs(t, err, ErrImportConfirmationRequired)
	assert.Contains(t, err.Error(), "23 task(s)")
	assert.Contains(t, err.Error(), `REC-1 (local "mine 1", file "theirs 1")`)
	assert.Contains(t, err.Error(), `REC-20 (local "mine 20", file "theirs 20")`)
	assert.NotContains(t, err.Error(), "REC-21 ")
	assert.Contains(t, err.Error(), "and 3 more")
}
