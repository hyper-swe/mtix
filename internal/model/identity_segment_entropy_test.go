// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package model_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// TestRenderUIDSegment_SameTimestampDifferentRandomBits_RendersDifferently:
// two UUIDv7 uids minted in the same millisecond share their 48-bit timestamp
// prefix and differ only in their random tail. The display segment must come
// from the random tail, so such uids never share a provisional id, and it must
// not carry the timestamp (ADR-003 §13, §14/F-6).
func TestRenderUIDSegment_SameTimestampDifferentRandomBits_RendersDifferently(t *testing.T) {
	const (
		uidA = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
		uidB = "0190a1b2-c3d4-7e5f-8a9b-1c1d2e3f4a5c"
	)
	segA, err := model.RenderUIDSegment(uidA)
	require.NoError(t, err)
	segB, err := model.RenderUIDSegment(uidB)
	require.NoError(t, err)

	assert.NotEqual(t, segA, segB, "same timestamp, different random bits")
	assert.Equal(t, "u0c1d2e3f4a5b", segA, "the trailing 12 hex digits of the uid")
	for _, seg := range []string{segA, segB} {
		assert.NotContains(t, seg, "0190a1b2c3d4", "the segment must not leak the timestamp")
		assert.True(t, model.IsUIDSegment(seg))
	}
}

// TestRenderUIDSegment_BackToBackUUIDv7_AllDistinct renders a burst of real
// UUIDv7 uids minted back to back (many within one millisecond); every
// segment is distinct, which a timestamp-prefix rendering fails by thousands.
func TestRenderUIDSegment_BackToBackUUIDv7_AllDistinct(t *testing.T) {
	const n = 2000
	seen := make(map[string]string, n)
	for i := 0; i < n; i++ {
		id, err := uuid.NewV7()
		require.NoError(t, err)
		seg, err := model.RenderUIDSegment(id.String())
		require.NoError(t, err)
		prev, dup := seen[seg]
		require.False(t, dup, "segment %s rendered for both %s and %s", seg, prev, id)
		seen[seg] = id.String()
		assert.False(t, strings.HasPrefix(strings.ReplaceAll(id.String(), "-", ""), seg[1:]),
			"segment must not be the uid's timestamp prefix")
	}
}
