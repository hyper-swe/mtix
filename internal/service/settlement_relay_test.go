// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// TestSettlePending_RelayAttached_IsNoOp: while a relay is attached the drain
// never contacts the settler and never renumbers (ADR-003 Addendum C rule 1).
func TestSettlePending_RelayAttached_IsNoOp(t *testing.T) {
	settler := &scriptedSettler{outcomes: []sqlite.SettleOutcome{sqlite.SettleConfirmed}}
	svc, s := newSettlementSvc(t, settler, alwaysReachable)
	svc.SetTransports(fakeTransports{relay: true, hub: true})
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, s.CreateNode(ctx, makeRootForSettle(s, "PROJ-1", "PROJ", now)))
	uid := makeProvisional(t, s, "PROJ-1", "PROJ", 1)

	settled, remaining, err := svc.SettlePending(ctx)
	require.NoError(t, err)
	assert.Zero(t, settled)
	assert.Zero(t, remaining)
	assert.Zero(t, settler.count(), "the hub is never asked to confirm a relay peer's claim")
	id, err := s.ResolveDisplayPathByUID(ctx, uid)
	require.NoError(t, err)
	assert.True(t, model.IsProvisional(id))
}

// TestSettlePending_RelayCarriedNode_CountedRemainingNotError: a store with
// relay history refuses at the store, and the drain reports it as remaining
// without failing (ADR-003 Addendum C), even when the probe says no relay.
func TestSettlePending_RelayCarriedNode_CountedRemainingNotError(t *testing.T) {
	settler := &scriptedSettler{outcomes: []sqlite.SettleOutcome{sqlite.SettleConfirmed}}
	svc, s := newSettlementSvc(t, settler, alwaysReachable)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, s.CreateNode(ctx, makeRootForSettle(s, "PROJ-1", "PROJ", now)))
	uid := makeProvisional(t, s, "PROJ-1", "PROJ", 1)
	require.NoError(t, s.AdvanceRelayIngestCursor(ctx, "0123456789abcdef-peer",
		sqlite.RelayIngestPosition{SegmentNo: 1, RS: 1, PubEpoch: 1}))

	settled, remaining, err := svc.SettlePending(ctx)
	require.NoError(t, err)
	assert.Zero(t, settled)
	assert.Zero(t, settler.count())
	assert.Zero(t, remaining, "the store lists nothing to settle, so nothing is pending either")
	id, err := s.ResolveDisplayPathByUID(ctx, uid)
	require.NoError(t, err)
	assert.True(t, model.IsProvisional(id))
}

// raceRelayStore is a SettlementStore double for the race the drain guards:
// relay history appears between PendingSettlements and SettleNode, so the
// uid is listed as ready and then refused with sqlite.ErrRelayCarried.
type raceRelayStore struct{ uids []string }

func (r *raceRelayStore) PendingSettlements(context.Context) ([]string, error) {
	return r.uids, nil
}

func (r *raceRelayStore) SettleNode(_ context.Context, _ sqlite.Settler, uid string) (string, error) {
	return "", fmt.Errorf("settle %s: %w", uid, sqlite.ErrRelayCarried)
}

// TestSettlePending_ErrRelayCarriedFromSettleNode_RemainingNotFailure runs the
// ErrRelayCarried branch of the drain: the node counts as remaining, the pass
// returns no error, nothing settles, and it is not logged as a node failure
// (the default branch would log settlement_node_failed) (ADR-003 Addendum C).
func TestSettlePending_ErrRelayCarriedFromSettleNode_RemainingNotFailure(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	settler := &scriptedSettler{outcomes: []sqlite.SettleOutcome{sqlite.SettleConfirmed}}
	svc := service.NewSettlementService(
		&raceRelayStore{uids: []string{"0192f2e0-7a3b-7c5f-b9d3-b973b966f8ce"}},
		settler, alwaysReachable, logger)

	settled, remaining, err := svc.SettlePending(context.Background())

	require.NoError(t, err)
	assert.Zero(t, settled)
	assert.Equal(t, 1, remaining)
	assert.NotContains(t, logs.String(), "settlement_node_failed",
		"a relay-carried node is expected, not a failure")
}
