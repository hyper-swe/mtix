// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-339.1: the channel source over the production reader (PolicyInboxReader)
// waits past the last seq it delivered, so a held event does not spin the pump.
package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/channel"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// The production wiring (cmd/mtix newChannelInboxSource) must keep the
// after-capable wait: without it InboxSource falls back to the level-triggered
// InboxWait and re-enters at once while an event stays unacked.
var _ channel.InboxAfterReader = (*PolicyInboxReader)(nil)

// A channel source over PolicyInboxReader yields a delivered-but-unacked event
// once, then its next round parks to the wait timeout with bounded full reads
// instead of returning at once (MTIX-339.1, FR-19.4).
func TestInboxSource_OverPolicyReader_HeldEventParksWithBoundedReads(t *testing.T) {
	b := newWatchBackend()
	b.add(sqlite.InboxEvent{Seq: 1, Body: "held"})
	svc := NewInboxService(b).WithInboxPolicy(eligibleNow())
	src := channel.NewInboxSource(NewPolicyInboxReader(svc), "w")

	first, err := src.Next(t.Context(), idleWaitLong)
	require.NoError(t, err)
	require.Len(t, first, 1, "the held event is pushed once")

	began := time.Now()
	second, err := src.Next(t.Context(), idleWaitLong)
	require.NoError(t, err)
	assert.Empty(t, second, "the already delivered event is not pushed again")
	assert.GreaterOrEqual(t, time.Since(began), idleWaitLong, "the round parked, it did not return at once")
	assert.LessOrEqual(t, b.listCalls(), 4, "a bounded number of full reads over both rounds")
}
