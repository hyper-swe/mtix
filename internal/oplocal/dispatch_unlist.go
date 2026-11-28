// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package oplocal

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// UnlistCheckout revokes a named checkout's listing and enrollment under the
// host routing lock. The path is a registry key and is never followed.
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
			return nil
		}
		return s.WriteJSON("boards", b)
	})
}

func withoutListedPath(rows []ListedBoard, path string) []ListedBoard {
	return slices.DeleteFunc(rows, func(row ListedBoard) bool { return row.Path == path })
}

func (b *DispatchBoards) unlistCheckout(path string, at time.Time) bool {
	listed := len(b.Listed)
	b.Listed = withoutListedPath(b.Listed, path)
	if len(b.Listed) == listed {
		return false
	}
	enrolled := len(b.Enrolled)
	b.Enrolled = slices.DeleteFunc(b.Enrolled, func(row EnrolledBoard) bool { return row.Path == path })
	if len(b.Enrolled) != enrolled {
		b.History = append(b.History, EnrollmentAudit{Path: path, Action: "unenroll", Mode: "yes", Source: "dispatcher unlist", At: at.UTC()})
	}
	return true
}
