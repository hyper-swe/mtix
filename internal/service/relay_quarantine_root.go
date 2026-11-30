// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"encoding/json"
	"fmt"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// RelayRootRecreateAdvice is the operator guidance for a skipped ROOT task
// creation on a peer that has a relay and no hub (FR-21 §7, ADR-003 Addendum
// C rule 1): roots are numbered by a hub, so --recreate is refused there. It is
// shared by the --recreate refusal and the doctor fix so the two cannot drift.
// acceptCmd is the exact accept command for the row.
func RelayRootRecreateAdvice(acceptCmd string) string {
	return "this record creates a root task and this peer has a relay and no hub, so it cannot number a root " +
		"and --recreate is refused here; the row stays open until you settle it: keep it unapplied here with " +
		acceptCmd + " (it stays stored only in this project), then create the root again on a hub-connected " +
		"peer (a peer with a hub DSN) with `mtix create`, reading the record's content with " +
		"`mtix sync quarantine list --json`; it reaches this peer through the relay. " +
		"The author peer still holds its own original root, so once the new root arrives it holds both " +
		"copies: close one with `mtix cancel <id> --reason \"duplicate of <other-id>\"`. " +
		"A deployment where no peer has a hub cannot create a root task at all"
}

// RelayRecordIsRootCreate reports whether a skipped relay record is a task
// creation with no parent, that is a root (the only creation a relay-only peer
// cannot recreate). A record that cannot be decoded is not reported as a root,
// so the caller falls back to its general guidance (FR-21 §7).
func RelayRecordIsRootCreate(row sqlite.RelayQuarantineRow) bool {
	if row.OpType != string(model.OpCreateNode) {
		return false
	}
	var ev model.SyncEvent
	var p model.CreateNodePayload
	if json.Unmarshal(row.Payload, &ev) != nil || json.Unmarshal(ev.Payload, &p) != nil {
		return false
	}
	return p.ParentID == ""
}

// refuseRelayOnlyRoot refuses a recreate that would create a root on a
// relay-only peer, before anything is written, so the row stays open. It names
// the accept command for this row and where the root must be recreated.
// Returns ErrInvalidInput.
func (r *RelayQuarantineResolver) refuseRelayOnlyRoot(row sqlite.RelayQuarantineRow, req *CreateNodeRequest,
	rows []sqlite.RelayQuarantineRow) error {
	if r.nodes.guardRootCreate(req) == nil {
		return nil
	}
	return fmt.Errorf("recreate relay record %s rs %d: %s: %w", row.PeerID, row.RS,
		RelayRootRecreateAdvice(relayAcceptCommand(relayHandleOf(rows, row.RelayQuarantineKey))), model.ErrInvalidInput)
}
