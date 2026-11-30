// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service_test

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// TestCreateNode_TwoRelayPeersConcurrentSameParent_NeverCollide runs truly
// concurrent child creates on two relay peers under one parent, released
// together by a barrier, over many rounds. A provisional id built from the
// uid's millisecond timestamp collides here, because both uids are minted in
// the same millisecond; one built from its random bits does not (FR-21 §7).
func TestCreateNode_TwoRelayPeersConcurrentSameParent_NeverCollide(t *testing.T) {
	const rounds = 200
	peerA, _ := newRelayNodeService(t, nil, nil)
	peerB, _ := newRelayNodeService(t, nil, nil)
	rootA := createRelayTestNode(t, peerA, "", "root")
	rootB := createRelayTestNode(t, peerB, "", "root")
	require.Equal(t, rootA.ID, rootB.ID)
	peerA.SetTransports(fakeTransports{relay: true})
	peerB.SetTransports(fakeTransports{relay: true})

	for round := 0; round < rounds; round++ {
		var ready, done sync.WaitGroup
		start := make(chan struct{})
		ids := make([]string, 2)
		errs := make([]error, 2)
		for i, peer := range []*service.NodeService{peerA, peerB} {
			ready.Add(1)
			done.Add(1)
			go func() {
				defer done.Done()
				ready.Done()
				<-start
				n, err := peer.CreateNode(context.Background(), &service.CreateNodeRequest{
					ParentID: rootA.ID, Project: "PROJ", Title: "child", Creator: "tester",
				})
				errs[i] = err
				if err == nil {
					ids[i] = n.ID
				}
			}()
		}
		ready.Wait()
		close(start)
		done.Wait()
		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
		require.NotEqual(t, ids[0], ids[1], "round %d: two relay peers minted the same id", round)
	}
}

// pendingCountingStore is a SettlementStore double that counts drain passes.
type pendingCountingStore struct{ passes atomic.Int32 }

func (p *pendingCountingStore) PendingSettlements(context.Context) ([]string, error) {
	p.passes.Add(1)
	return nil, nil
}

func (p *pendingCountingStore) SettleNode(context.Context, sqlite.Settler, string) (string, error) {
	return "", sqlite.ErrAncestorUnsettled
}

// TestCreateNode_RelayAttachedWithReachableHub_SchedulesNoBackgroundSettlement
// pins the service half of rule 4(a): with a reachable hub and a relay
// attached, create never starts a background settlement pass. The settlement
// service itself has no transports here, so any pass it ran would reach the
// store; FlushSettlement's one final synchronous pass is the only allowed
// pass (ADR-003 Addendum C rule 1).
func TestCreateNode_RelayAttachedWithReachableHub_SchedulesNoBackgroundSettlement(t *testing.T) {
	settler := &scriptedSettler{outcomes: []sqlite.SettleOutcome{sqlite.SettleConfirmed}}
	pending := &pendingCountingStore{}
	settle := service.NewSettlementService(pending, settler, alwaysReachable, slog.Default())
	svc, _ := newRelayNodeService(t, fakeTransports{relay: true, hub: true}, settle)

	root := createRelayTestNode(t, svc, "", "root")
	child := createRelayTestNode(t, svc, root.ID, "child")
	svc.FlushSettlement(context.Background())

	assert.Equal(t, int32(1), pending.passes.Load(),
		"only FlushSettlement's final pass may drain; create must schedule none")
	assert.Zero(t, settler.count())
	assert.True(t, model.IsProvisional(child.ID), child.ID)
}
