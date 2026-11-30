// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package model_test

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// v054UIDSegment is the uid-segment grammar the v0.5.4-beta reader enforces
// (IsUIDSegment and ValidateNodeID at tag v0.5.4-beta, internal/model/identity.go:
// numeric root, then each child segment a number or the marker "u" followed by a
// non-empty run of lowercase hex; the sync-id check on main is the same
// grammar). It is restated here as a fixture so a
// future change to the segment shape cannot silently stall v0.5.4 relay and hub
// readers (FR-21 §7, ADR-003 Addendum C rule 1).
var v054UIDSegment = regexp.MustCompile(`^u[0-9a-f]+$`)

// TestValidateSyncNodeID_V054ProvisionalChild_Accepted: relay-minted provisional
// children are the ids a v0.5.4-beta reader must accept as sync ids.
func TestValidateSyncNodeID_V054ProvisionalChild_Accepted(t *testing.T) {
	const uid = "0192f2e0-7a3b-7c5f-b9d3-b973b966f8ce"
	tests := []struct {
		name   string
		parent string
		want   string
	}{
		{"child of a root", "PROJ-1", "PROJ-1.ub973b966f8ce"},
		{"child of a provisional child", "PROJ-1.ub973b966f8ce", "PROJ-1.ub973b966f8ce.ub973b966f8ce"},
		{"child of a settled child", "PROJ-1.2", "PROJ-1.2.ub973b966f8ce"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := model.BuildProvisionalID(tt.parent, uid)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got, "the id shape v0.5.4-beta readers were built against")
			require.NoError(t, model.ValidateSyncNodeID(got))
			require.NoError(t, model.ValidateNodeID(got), "the check the v0.5.4-beta reader runs")
			assert.True(t, model.IsProvisional(got))
			for _, seg := range model.ParseUIDSegments(got) {
				assert.Regexp(t, v054UIDSegment, seg)
			}
		})
	}
}

// TestValidateSyncNodeID_ProvisionalRoot_Rejected: roots stay numeric, so a
// relay peer can never mint one (ADR-003 §4).
func TestValidateSyncNodeID_ProvisionalRoot_Rejected(t *testing.T) {
	require.Error(t, model.ValidateSyncNodeID("PROJ-u0192f2e07a3b"))
}
