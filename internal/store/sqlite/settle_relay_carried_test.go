// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// settleRelayFixture stores a clean root and one provisional child.
func settleRelayFixture(t *testing.T) (*sqlite.Store, *model.Node) {
	t.Helper()
	s := newTestStore(t)
	ctx := context.Background()
	root := makeRootNode("PROJ-1", "PROJ", "root", time.Now().UTC().Truncate(time.Second))
	require.NoError(t, s.CreateNode(ctx, root))
	return s, provisionalChild(t, s, "PROJ-1", "PROJ", "child", 1)
}

func touchRelay(t *testing.T, s *sqlite.Store, how string) {
	t.Helper()
	ctx := context.Background()
	switch how {
	case "published":
		require.NoError(t, s.AdvanceRelayPushCursor(ctx, 1, 2))
	case "ingested":
		require.NoError(t, s.AdvanceRelayIngestCursor(ctx, "0123456789abcdef-peer",
			sqlite.RelayIngestPosition{SegmentNo: 1, RS: 1, PubEpoch: 1}))
	}
}

// TestPendingSettlements_RelayTouchedStore_ReturnsNone: published or ingested
// relay history means nothing is offered for settlement (ADR-003 Addendum C).
func TestPendingSettlements_RelayTouchedStore_ReturnsNone(t *testing.T) {
	for _, how := range []string{"published", "ingested"} {
		t.Run(how, func(t *testing.T) {
			s, _ := settleRelayFixture(t)
			touchRelay(t, s, how)
			got, err := s.PendingSettlements(context.Background())
			require.NoError(t, err)
			assert.Empty(t, got)
		})
	}
}

// TestSettleNode_PublishedProvisional_ReturnsErrRelayCarried and the ingested
// twin: the settler is never asked and the id never changes.
func TestSettleNode_PublishedProvisional_ReturnsErrRelayCarried(t *testing.T) {
	for _, how := range []string{"published", "ingested"} {
		t.Run(how, func(t *testing.T) {
			s, child := settleRelayFixture(t)
			touchRelay(t, s, how)
			settler := &recordingSettler{outcomes: []sqlite.SettleOutcome{sqlite.SettleConfirmed}}

			_, err := s.SettleNode(context.Background(), settler, child.UID)
			require.ErrorIs(t, err, sqlite.ErrRelayCarried)
			assert.Zero(t, settler.callCount())
			got, err := s.ResolveDisplayPathByUID(context.Background(), child.UID)
			require.NoError(t, err)
			assert.Equal(t, child.ID, got)
		})
	}
}

// TestSettleNode_NoRelayHistory_SettlesAsBefore is the hub-only regression.
func TestSettleNode_NoRelayHistory_SettlesAsBefore(t *testing.T) {
	s, child := settleRelayFixture(t)
	settler := &recordingSettler{outcomes: []sqlite.SettleOutcome{sqlite.SettleConfirmed}}
	id, err := s.SettleNode(context.Background(), settler, child.UID)
	require.NoError(t, err)
	assert.Equal(t, "PROJ-1.1", id)
}

// TestSettleNode_HubSyncOnHybridPeer_RelayCarriedStaysProvisional: a hybrid
// peer that published the create keeps it provisional through a hub settle pass.
func TestSettleNode_HubSyncOnHybridPeer_RelayCarriedStaysProvisional(t *testing.T) {
	s, child := settleRelayFixture(t)
	touchRelay(t, s, "published")
	settler := &recordingSettler{outcomes: []sqlite.SettleOutcome{sqlite.SettleConfirmed}}

	pending, err := s.PendingSettlements(context.Background())
	require.NoError(t, err)
	for _, uid := range pending {
		_, _ = s.SettleNode(context.Background(), settler, uid)
	}
	got, err := s.ResolveDisplayPathByUID(context.Background(), child.UID)
	require.NoError(t, err)
	assert.True(t, model.IsProvisional(got))
}
