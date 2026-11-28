// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package oplocal

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
)

// UnlistCheckout revokes a named checkout's listing and enrollment under the
// host routing lock (FR-20.4, MTIX-112.19.13). It is the host-side consented
// recovery after a listed board's store is recreated: ADR-007 decides that
// attach never lets repository content authorize or restore a listing, so only
// this operator verb removes one, and a later agent register lists the
// replacement. The path is a registry key compared literally and never followed.
//
// Every removal appends an "unlist" audit entry (plus "unenroll" when an
// enrollment went with it). A path that matches no listing returns an error
// wrapping model.ErrNotFound, so a non-physical spelling is never mistaken for
// success.
func (s *State) UnlistCheckout(ctx context.Context, path string, at time.Time) error {
	if !cleanAbsolute(path) || at.IsZero() {
		return invalid("unlisting requires an absolute checkout path and audit time")
	}
	return s.withRouting(ctx, true, func() error {
		b, err := s.dispatchBoardsLocked()
		if err != nil {
			return fmt.Errorf("read dispatch registry: %w", err)
		}
		legacy, err := s.listedBoardsLocked()
		if err != nil {
			return fmt.Errorf("read legacy listings: %w", err)
		}
		kept := withoutListedPath(legacy, path)
		if len(kept) != len(legacy) {
			// Materialize the merged registry before retiring the legacy copy.
			// Until the last write, every interrupted read sees the old binding.
			if err := s.WriteJSON("boards", b); err != nil {
				return fmt.Errorf("materialize legacy listings: %w", err)
			}
			if err := s.WriteJSON("listed-boards", kept); err != nil {
				return fmt.Errorf("retire legacy listing: %w", err)
			}
		}
		if !b.unlistCheckout(path, at) {
			return fmt.Errorf("no listing matches this path (the registry key is compared literally as the physical checkout path printed by doctor): %w", model.ErrNotFound)
		}
		return s.WriteJSON("boards", b)
	})
}

func withoutListedPath(rows []ListedBoard, path string) []ListedBoard {
	return slices.DeleteFunc(rows, func(row ListedBoard) bool { return row.Path == path })
}

// unlistCheckout removes the listing and any enrollment for path and records
// the operator-consented removal in History. It reports false, changing
// nothing, when no listing matches.
func (b *DispatchBoards) unlistCheckout(path string, at time.Time) bool {
	listed := len(b.Listed)
	b.Listed = withoutListedPath(b.Listed, path)
	if len(b.Listed) == listed {
		return false
	}
	enrolled := len(b.Enrolled)
	b.Enrolled = slices.DeleteFunc(b.Enrolled, func(row EnrolledBoard) bool { return row.Path == path })
	if len(b.Enrolled) != enrolled {
		b.History = append(b.History, unlistAudit(path, "unenroll", at))
	}
	b.History = append(b.History, unlistAudit(path, "unlist", at))
	return true
}

func unlistAudit(path, action string, at time.Time) EnrollmentAudit {
	return EnrollmentAudit{Path: path, Action: action, Mode: "yes", Source: "dispatcher unlist", At: at.UTC()}
}
