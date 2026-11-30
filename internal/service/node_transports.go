// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

// TransportProbe tells the service layer which sync transports this store
// has (FR-21 §7, ADR-003 Addendum C rule 1). It is injected at process
// setup; the service never reads configuration files itself.
//
// Implementations must be cheap and must fail closed: when the relay
// setting cannot be read, RelayAttached reports true, because a store
// that may be on a relay must never mint a clean number that could
// collide with a hub grant.
type TransportProbe interface {
	// RelayAttached reports whether a file relay is attached (sync.relay.dir).
	RelayAttached() bool
	// HubConfigured reports whether this store has a hub transport (a hub DSN).
	HubConfigured() bool
}

// SetTransports attaches the transport probe (FR-21 §7). It is wired once
// during process setup, before concurrent use. When unset, the store is
// treated as having neither transport: creation keeps its prior behavior.
func (svc *NodeService) SetTransports(p TransportProbe) {
	svc.transports = p
}

// relayAttached reports whether a relay is attached to this store.
func (svc *NodeService) relayAttached() bool {
	return svc.transports != nil && svc.transports.RelayAttached()
}

// hubConfigured reports whether a hub transport is configured.
func (svc *NodeService) hubConfigured() bool {
	return svc.transports != nil && svc.transports.HubConfigured()
}

// rootNeedsHubMessage is the refusal text (wrapped with model.ErrInvalidInput)
// for a root create on a relay-only store (ADR-003 §4: roots are hub-numbered).
const rootNeedsHubMessage = "root tasks need a hub: this store has a relay attached " +
	"(sync.relay.dir) and no hub, so it cannot number a root; create the root on a " +
	"hub-connected peer (a peer with a hub DSN) and let it reach this store through the relay"
