// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// fakeTransports is a TransportProbe double (FR-21 §7).
type fakeTransports struct{ relay, hub bool }

func (f fakeTransports) RelayAttached() bool { return f.relay }
func (f fakeTransports) HubConfigured() bool { return f.hub }

// newRelayNodeService builds a NodeService over a fresh store with the given
// transports and optional settlement (ADR-003 Addendum C rule 1 tests).
func newRelayNodeService(
	t *testing.T, tr service.TransportProbe, settle *service.SettlementService,
) (*service.NodeService, *sqlite.Store) {
	t.Helper()
	s, err := sqlite.New(t.TempDir(), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	svc := service.NewNodeService(s, &service.NoopBroadcaster{}, &service.StaticConfig{}, slog.Default(),
		func() time.Time { return time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC) })
	if tr != nil {
		svc.SetTransports(tr)
	}
	if settle != nil {
		svc.SetSettlement(settle)
	}
	return svc, s
}

func createRelayTestNode(t *testing.T, svc *service.NodeService, parent, title string) *model.Node {
	t.Helper()
	n, err := svc.CreateNode(context.Background(), &service.CreateNodeRequest{
		ParentID: parent, Project: "PROJ", Title: title, Creator: "tester",
	})
	require.NoError(t, err)
	return n
}

// TestCreateNode_RelayAttachedChild_IsProvisional pins which creates are born
// provisional: a relay forces it with or without settlement; hub-only and
// standalone stores keep clean numbers (FR-21 §7, ADR-003 Addendum C rule 1).
func TestCreateNode_RelayAttachedChild_IsProvisional(t *testing.T) {
	tests := []struct {
		name            string
		probe           service.TransportProbe
		withUnreachable bool
		wantProvisional bool
	}{
		{"relay only, no settlement", fakeTransports{relay: true}, false, true},
		{"relay and hub, no settlement", fakeTransports{relay: true, hub: true}, false, true},
		{"relay with unreachable settlement", fakeTransports{relay: true}, true, true},
		{"hub only keeps clean numbers", fakeTransports{hub: true}, false, false},
		{"no probe keeps clean numbers", nil, false, false},
		{"neither transport keeps clean numbers", fakeTransports{}, false, false},
		{"unreachable settlement alone stays provisional", fakeTransports{hub: true}, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var settle *service.SettlementService
			if tt.withUnreachable {
				settle = service.NewSettlementService(nil, &scriptedSettler{
					outcomes: []sqlite.SettleOutcome{sqlite.SettleUnreachable},
				}, neverReachable, slog.Default())
			}
			svc, _ := newRelayNodeService(t, nil, settle)
			// The root is created before the relay is attached (roots need a hub).
			root := createRelayTestNode(t, svc, "", "root")
			if tt.probe != nil {
				svc.SetTransports(tt.probe)
			}
			child := createRelayTestNode(t, svc, root.ID, "child")
			assert.Equal(t, tt.wantProvisional, model.IsProvisional(child.ID), child.ID)
			if !tt.wantProvisional {
				assert.Equal(t, root.ID+".1", child.ID)
			}
		})
	}
}

// TestCreateNode_TwoRelayPeersSameParent_DistinctProvisionalIDs shows two
// relay peers that create under the same parent get two provisional nodes with
// different ids, so a relay merge cannot collide (FR-21 §7).
func TestCreateNode_TwoRelayPeersSameParent_DistinctProvisionalIDs(t *testing.T) {
	peerA, _ := newRelayNodeService(t, nil, nil)
	peerB, _ := newRelayNodeService(t, nil, nil)
	rootA := createRelayTestNode(t, peerA, "", "root")
	rootB := createRelayTestNode(t, peerB, "", "root")
	require.Equal(t, rootA.ID, rootB.ID, "both peers start from the same synced root")
	peerA.SetTransports(fakeTransports{relay: true})
	peerB.SetTransports(fakeTransports{relay: true})

	a := createRelayTestNode(t, peerA, rootA.ID, "from a")
	b := createRelayTestNode(t, peerB, rootB.ID, "from b")

	assert.True(t, model.IsProvisional(a.ID))
	assert.True(t, model.IsProvisional(b.ID))
	assert.NotEqual(t, a.ID, b.ID)
	require.NoError(t, model.ValidateSyncNodeID(a.ID))
	require.NoError(t, model.ValidateSyncNodeID(b.ID))
}

// TestCreateNode_RootOnRelayOnlyStore_ReturnsInvalidInputWithHubPeerMessage
// pins the refusal and that it consumes no sequence number (ADR-003 §4).
func TestCreateNode_RootOnRelayOnlyStore_ReturnsInvalidInputWithHubPeerMessage(t *testing.T) {
	svc, _ := newRelayNodeService(t, fakeTransports{relay: true}, nil)

	_, err := svc.CreateNode(context.Background(), &service.CreateNodeRequest{
		Project: "PROJ", Title: "root", Creator: "tester",
	})
	require.ErrorIs(t, err, model.ErrInvalidInput)
	assert.Contains(t, err.Error(), "hub-connected peer")
	assert.Contains(t, err.Error(), "root tasks need a hub")

	// No sequence was consumed: the first root created once a hub exists is 1.
	svc.SetTransports(fakeTransports{relay: true, hub: true})
	root := createRelayTestNode(t, svc, "", "root")
	assert.Equal(t, "PROJ-1", root.ID)
}

// TestCreateNode_RootOnHybridStore_Succeeds: relay plus hub may create roots.
func TestCreateNode_RootOnHybridStore_Succeeds(t *testing.T) {
	svc, _ := newRelayNodeService(t, fakeTransports{relay: true, hub: true}, nil)
	root := createRelayTestNode(t, svc, "", "root")
	assert.Equal(t, "PROJ-1", root.ID)
}

// TestCreateNode_HubOnlyStore_KeepsCleanNumbers is the no-behaviour-change
// guard: hub-only and standalone stores accept roots and number children clean.
func TestCreateNode_HubOnlyStore_KeepsCleanNumbers(t *testing.T) {
	for _, tr := range []service.TransportProbe{nil, fakeTransports{}, fakeTransports{hub: true}} {
		svc, _ := newRelayNodeService(t, tr, nil)
		root := createRelayTestNode(t, svc, "", "root")
		child := createRelayTestNode(t, svc, root.ID, "child")
		assert.Equal(t, "PROJ-1", root.ID)
		assert.Equal(t, "PROJ-1.1", child.ID)
	}
}
