// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

// relayTransportProbe reports this project's sync transports to the service
// layer (FR-21 §7, ADR-003 Addendum C rule 1). It reads configuration at each
// call, so `mtix config set sync.relay.dir` applies without a restart.
type relayTransportProbe struct{}

// RelayAttached reports whether sync.relay.dir is set. It fails closed: a
// config read error counts as attached, so a store that may be on a relay
// never mints a clean number that could collide with a hub grant.
func (relayTransportProbe) RelayAttached() bool {
	return relayAttachedFrom(relayDirChecked())
}

// relayAttachedFrom decides attachment from one read of sync.relay.dir. A read
// error counts as attached (fail closed). The error cannot be induced through
// the config service for a known key, so the decision is a function of its own,
// pinned by TestRelayAttachedFrom_ReadError_FailsClosedAsAttached.
func relayAttachedFrom(dir string, err error) bool {
	if err != nil {
		return true
	}
	return dir != ""
}

// HubConfigured reports whether a hub DSN is configured for this project
// (the same test the payload-cap warnings use).
func (relayTransportProbe) HubConfigured() bool {
	return hubConfigured(app.mtixDir)
}

// relayModeRowDetail is the doctor text for a relay-attached store (FR-21 §7).
// hub is whether the store also has a hub transport.
func relayModeRowDetail(hub bool) string {
	const base = "relay attached: child ids are provisional (uid-tailed) and " +
		"relay-carried tasks are never settled or renumbered"
	if hub {
		return base + "; this peer also has a hub and may create roots"
	}
	return base + "; root creates are refused on this peer, so create roots on a hub-connected peer"
}
