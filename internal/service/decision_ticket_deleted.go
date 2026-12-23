// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import "github.com/hyper-swe/mtix/internal/model"

// DecisionDelete (ADR-008 §3.5, MTIX-219 decisions feature) contains the stored facts from one journal delete. Path is nil
// for legacy payloads; NodeID is the envelope path, which can be renamed.
type DecisionDelete struct {
	UID, NodeID string
	Path        *string
	Cascade     bool
	// Who recorded the delete, for display only: the fold reads neither
	// (MTIX-219.23). Empty where the caller has no use for them.
	EventID, Author string
	Row             int64 // its journal row on this replica; history paging only
}

// DecisionTicketDeleted implements ADR-008 §3.5 (MTIX-219 decisions feature; no
// FR number is assigned in REQUIREMENTS.md yet) for an A1-validated snapshot.
// A UID match anywhere takes precedence over every path-only match.
func DecisionTicketDeleted(ticket model.DecisionTicket, deletes []DecisionDelete) (deleted, byPath bool) {
	matched, byPath := matchingTicketDeletes(ticket, deletes)
	return len(matched) > 0, byPath
}

// matchingTicketDeletes returns the deletes that make the predicate hold: every
// UID match anywhere in the chain, or, only when there is none, every permitted
// path match. byPath reports the second case. A delete that matches at more
// than one place in the chain can appear more than once.
func matchingTicketDeletes(ticket model.DecisionTicket, deletes []DecisionDelete) (matched []DecisionDelete, byPath bool) {
	var paths []DecisionDelete
	for i, path := range ticket.Paths {
		uid := ticket.UID
		if i > 0 {
			uid = ticket.Ancestors[i-1]
		}
		for _, d := range deletes {
			if i > 0 && !d.Cascade {
				continue
			}
			if uid != "" && uid == d.UID {
				matched = append(matched, d)
			} else if ticket.PathMatch[i] && d.matchesPath(uid, path) {
				paths = append(paths, d)
			}
		}
	}
	if len(matched) > 0 {
		return matched, false
	}
	return paths, len(paths) > 0
}

func (d DecisionDelete) matchesPath(uid, path string) bool {
	storedPath := d.NodeID
	if d.Path != nil {
		storedPath = *d.Path
	}
	return storedPath == path && (d.UID == "" || uid == "" || model.IsBackfillUID(d.UID) || model.IsBackfillUID(uid))
}
