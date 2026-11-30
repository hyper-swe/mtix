// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

func relayDecomposeInputs() []service.DecomposeInput {
	return []service.DecomposeInput{{Title: "one"}, {Title: "two"}, {Title: "three"}}
}

// TestDecompose_RelayAttached_ChildrenAreProvisionalAndDistinct: decompose is a
// child-minting path, so on a relay-attached store it takes the same
// provisional decision as CreateNode; clean ids here would collide with a
// second relay peer decomposing under the same parent (FR-21 §7).
func TestDecompose_RelayAttached_ChildrenAreProvisionalAndDistinct(t *testing.T) {
	tests := []struct {
		name            string
		probe           service.TransportProbe
		wantProvisional bool
	}{
		{"relay only", fakeTransports{relay: true}, true},
		{"relay and hub", fakeTransports{relay: true, hub: true}, true},
		{"hub only keeps clean numbers", fakeTransports{hub: true}, false},
		{"no transports keeps clean numbers", fakeTransports{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, _ := newRelayNodeService(t, nil, nil)
			root := createRelayTestNode(t, svc, "", "root")
			svc.SetTransports(tt.probe)

			ids, err := svc.Decompose(context.Background(), root.ID, relayDecomposeInputs(), "tester")
			require.NoError(t, err)
			require.Len(t, ids, 3)

			seen := map[string]bool{}
			for i, id := range ids {
				assert.Equal(t, tt.wantProvisional, model.IsProvisional(id), id)
				require.NoError(t, model.ValidateSyncNodeID(id))
				assert.False(t, seen[id], "duplicate id %s", id)
				seen[id] = true
				if !tt.wantProvisional {
					assert.Equal(t, root.ID+"."+string(rune('1'+i)), id)
				}
			}
		})
	}
}

// TestDecomposeDryRun_RelayAttached_PreviewsProvisionalChildren: the preview
// must not show clean ids for children that will be born provisional.
func TestDecomposeDryRun_RelayAttached_PreviewsProvisionalChildren(t *testing.T) {
	tests := []struct {
		name            string
		probe           service.TransportProbe
		wantProvisional bool
	}{
		{"relay only", fakeTransports{relay: true}, true},
		{"hub only", fakeTransports{hub: true}, false},
		{"no transports", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, _ := newRelayNodeService(t, nil, nil)
			root := createRelayTestNode(t, svc, "", "root")
			if tt.probe != nil {
				svc.SetTransports(tt.probe)
			}

			proposed, err := svc.DecomposeDryRun(context.Background(), root.ID, relayDecomposeInputs())
			require.NoError(t, err)
			require.Len(t, proposed, 3)
			for i, p := range proposed {
				assert.Equal(t, tt.wantProvisional, p.Provisional)
				if tt.wantProvisional {
					assert.Contains(t, p.ID, root.ID+".u", "provisional preview id")
				} else {
					assert.Equal(t, root.ID+"."+string(rune('1'+i)), p.ID)
				}
			}
		})
	}
}
