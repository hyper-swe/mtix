// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/store/postgres/transport"
)

// relayTestHubDSN marks a fixture as a hybrid peer. Nothing connects to it:
// create only asks whether a hub is configured.
const relayTestHubDSN = "postgres://u@127.0.0.1:1/db"

// runCreateAsHybridPeer creates a root task as a peer that has both a relay and
// a hub. A relay-only peer refuses root creates (ADR-003 Addendum C rule 1), so
// fixtures that need a root on a relay board create it through this helper.
func runCreateAsHybridPeer(t *testing.T, title string) error {
	t.Helper()
	t.Setenv(transport.EnvDSN, relayTestHubDSN)
	defer t.Setenv(transport.EnvDSN, "")
	return runCreate(title, "", "", 3, "", "", "", "", "")
}

func findDoctorCheck(report DoctorReport, name string) (DoctorCheck, bool) {
	for _, c := range report.Checks {
		if c.Name == name {
			return c, true
		}
	}
	return DoctorCheck{}, false
}

// TestRelayTransportProbe_ConfigStates_ReportsAttachmentAndHub covers the
// probe the node service reads at each create (FR-21 §7).
func TestRelayTransportProbe_ConfigStates_ReportsAttachmentAndHub(t *testing.T) {
	tests := []struct {
		name      string
		relayDir  string
		dsn       string
		wantRelay bool
		wantHub   bool
	}{
		{"nothing configured", "", "", false, false},
		{"relay only", "relay", "", true, false},
		{"hub only", "", "postgres://u@h/db", false, true},
		{"relay and hub", "relay", "postgres://u@h/db", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			initTestApp(t)
			t.Setenv(transport.EnvDSN, tt.dsn)
			if tt.relayDir != "" {
				setDiagnosticConfig(t, "sync.relay.dir", t.TempDir())
			}
			p := relayTransportProbe{}
			assert.Equal(t, tt.wantRelay, p.RelayAttached())
			assert.Equal(t, tt.wantHub, p.HubConfigured())
		})
	}
}

// TestRelayAttachedFrom_ReadError_FailsClosedAsAttached: when sync.relay.dir
// cannot be read the probe says attached, so a store that may be on a relay
// never mints a clean number or a root (FR-21 §7). The error wins even when
// the (unreliable) value read alongside it is empty.
func TestRelayAttachedFrom_ReadError_FailsClosedAsAttached(t *testing.T) {
	readErr := errors.New("read sync.relay.dir: unreadable")
	tests := []struct {
		name string
		dir  string
		err  error
		want bool
	}{
		{"read error with empty value", "", readErr, true},
		{"read error with a value", "relay", readErr, true},
		{"empty dir", "", nil, false},
		{"configured dir", "relay", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, relayAttachedFrom(tt.dir, tt.err))
		})
	}
}

// TestDoctor_RelayAttached_ShowsProvisionalModeRow: a relay-attached store
// shows the row, passing, with the root rule when no hub is configured.
func TestDoctor_RelayAttached_ShowsProvisionalModeRow(t *testing.T) {
	for _, hub := range []bool{false, true} {
		initDiagnosticRelay(t, false)
		if hub {
			t.Setenv(transport.EnvDSN, "postgres://u@h/db")
		} else {
			t.Setenv(transport.EnvDSN, "")
		}
		got := appendRelayChecks(t.Context(), DoctorReport{OverallPass: true})
		row, ok := findDoctorCheck(got, "relay provisional mode")
		require.True(t, ok, "row present")
		assert.True(t, row.Pass)
		assert.Contains(t, row.Detail, "provisional")
		assert.Contains(t, row.Detail, "never settled or renumbered")
		if hub {
			assert.Contains(t, row.Detail, "may create roots")
		} else {
			assert.Contains(t, row.Detail, "hub-connected peer")
		}
	}
}

// TestDoctor_NoRelay_OmitsProvisionalModeRow: no relay, no row.
func TestDoctor_NoRelay_OmitsProvisionalModeRow(t *testing.T) {
	initTestApp(t)
	got := appendRelayChecks(t.Context(), DoctorReport{OverallPass: true})
	_, ok := findDoctorCheck(got, "relay provisional mode")
	assert.False(t, ok)
}
