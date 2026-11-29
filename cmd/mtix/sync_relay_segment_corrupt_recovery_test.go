// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// Pins the exact RELAY_SEGMENT_CORRUPT fix text (MTIX-265.1): it offers only
// the recovery a test proves works (restoring the original segment file).
package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRelayStallRecovery_SegmentCorrupt_OffersOnlyTestProvenRecoveries(t *testing.T) {
	got := relayStallRecovery("RELAY_SEGMENT_CORRUPT")
	require.Equal(t, relaySegmentCorruptRecovery, got)
	require.True(t, strings.HasPrefix(got, "restore the original segment file"), "the proven recovery leads")
	require.Contains(t, got, "`mtix sync relay republish` and `reset-peer` do not clear a damaged segment")
	require.Contains(t, got, "a new project cloned from a snapshot stops at it again")
	low := strings.ToLower(got)
	// republish and reset-peer appear only inside the sentence that refuses them,
	// in any wording or casing.
	require.Equal(t, 1, strings.Count(low, "republish"))
	require.Equal(t, 1, strings.Count(low, "reset-peer"))
	require.Equal(t, 1, strings.Count(low, "reset peer")+strings.Count(low, "reset-peer"))
	for _, offered := range []string{"re-bootstrap", "rebootstrap", "rejoin", "ask that peer", "--from"} {
		require.NotContains(t, low, offered)
	}
}
