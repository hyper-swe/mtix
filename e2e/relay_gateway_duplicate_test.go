// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/relay/lifecycle"
	"github.com/hyper-swe/mtix/internal/relay/metadata"
	"github.com/hyper-swe/mtix/internal/relay/tick"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/hyper-swe/mtix/internal/testutil"
	"github.com/stretchr/testify/require"
)

// countRows returns how many rows of table name the event id has in s.
func countRows(t *testing.T, s *sqlite.Store, table, eventID string) int {
	t.Helper()
	var n int
	// The query is chosen from three constants by the caller's table name; no
	// input is ever concatenated into SQL.
	query := map[string]string{
		"applied_events":        `SELECT COUNT(*) FROM applied_events WHERE event_id = ?`,
		"sync_events":           `SELECT COUNT(*) FROM sync_events WHERE event_id = ?`,
		"relay_forward_pending": `SELECT COUNT(*) FROM relay_forward_pending WHERE event_id = ?`,
	}[table]
	require.NotEmpty(t, query, table)
	require.NoError(t, s.ReadDB().QueryRowContext(t.Context(), query, eventID).Scan(&n))
	return n
}

// TestRelayGate_HybridGateway_DuplicateAppliesOnceAndIsNotEchoedToHub is the
// strict half of FR-21 §11.7 (MTIX-64.9.2), built on the same hub, gateway and
// relay peer as TestRelayGate_HybridGateway_ForwardsBothWaysAndAppliesDuplicateOnce.
// An event that reaches the gateway over the hub and again over the relay is
// recorded once (one applied_events and one sync_events row) and, because the
// hub already has it, is not queued to go back to the hub: only the relay
// peer's own event is in relay_forward_pending. The sibling test pins the
// visible journal ids; this one pins the effects a second application would
// have. The named sibling pins the once-only row counts too (it is the test that
// must fail when both dedupe guards are off); this one adds the exact contents of
// the hub push queue.
func TestRelayGate_HybridGateway_DuplicateAppliesOnceAndIsNotEchoedToHub(t *testing.T) {
	now := testutil.FixedClock(time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC))
	hub, gateway, peer := gatewayStore(t, now), gatewayStore(t, now), gatewayStore(t, now)
	g := tick.StackConfig{Store: gateway, PeerID: "0123456789abcdef", RelayDir: t.TempDir(), Now: now}
	p := tick.StackConfig{Store: peer, PeerID: "fedcba9876543210", RelayDir: g.RelayDir, Now: now}
	_, err := lifecycle.Init(lifecycle.InitRequest{
		RelayDir: g.RelayDir, RelayID: "01a0238b-d7d5-77cc-95c6-98a472ed7803",
		CreatedAt: now(), CreatedBy: g.PeerID,
		Projects: []metadata.Project{{Prefix: "TEST", FirstEventHash: "aaaa"}},
	})
	require.NoError(t, err)
	fromHub := gatewayNode(t, hub, "TEST-1", 1)
	fromPeer := gatewayNode(t, peer, "TEST-2", 2)

	hubApply(t, gateway, fromHub) // the hub transport delivers the event
	gatewayTick(t, g)
	gatewayTick(t, p) // the relay transport carries the same event to the peer ...
	gatewayTick(t, p) // ... which republishes it
	gatewayTick(t, g) // so it arrives at the gateway a second time

	for _, id := range []string{fromHub.EventID, fromPeer.EventID} {
		require.Equal(t, 1, countRows(t, gateway, "applied_events", id), "applied once: %s", id)
		require.Equal(t, 1, countRows(t, gateway, "sync_events", id), "journaled once: %s", id)
	}
	require.Zero(t, countRows(t, gateway, "relay_forward_pending", fromHub.EventID),
		"the hub's own event is never queued to be forwarded back to the hub")
	require.Equal(t, 1, countRows(t, gateway, "relay_forward_pending", fromPeer.EventID),
		"the relay peer's event is queued to be forwarded to the hub once")
	outgoing, err := gateway.ReadPendingEvents(t.Context(), 10)
	require.NoError(t, err)
	var pending []string
	for _, event := range outgoing {
		pending = append(pending, event.EventID)
	}
	require.Equal(t, []string{fromPeer.EventID}, pending,
		"only the relay peer's event is queued for the hub; the hub's own event is not echoed back")
}
