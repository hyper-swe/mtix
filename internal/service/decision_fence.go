// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"fmt"
)

// DecisionFence is the decision index position a write's lookups saw
// (MTIX-219.46). The key, current-request, rate and card lookups run outside
// the write transaction, so another process can write a decision in between.
// The store's write transaction refuses with ErrDecisionFenceMoved when a
// decision event past Rowid was written by one of Authors or targets a Watch
// id, a ticket delete arrived after JournalTail, or the index was rebuilt since; the service then redoes the whole
// operation, so two processes racing on one key resolve as if they had run
// one after the other (replay, supersede, RATE_LIMITED, or the card's new
// state).
//
// The fence is conservative: such an event synced in from another replica
// between the lookups and the write also moves it, and the operation
// is redone although no local race happened. Nothing on the wire changes.
type DecisionFence struct {
	Rowid       int64
	JournalTail int64
	Rebuilt     string
	Authors     []string
	Watch       []string
}

// decisionWriteAttempts bounds the redo loop. It is not configurable.
const decisionWriteAttempts = 3

// decisionRaceCode tells callers to retry after repeated board changes.
// CONFLICT means the card's state prevents the write instead.
const decisionRaceCode = DecisionBusy

// fenced runs op up to decisionWriteAttempts times while the fence moves.
// what names the decision or request key for the exhaustion message.
func (s *DecisionService) fenced(what string, op func() (DecisionResult, error)) (DecisionResult, error) {
	for range decisionWriteAttempts {
		res, err := op()
		if !errors.Is(err, ErrDecisionFenceMoved) {
			return res, err
		}
	}
	return DecisionResult{}, decisionFail(decisionRaceCode, "retry the command",
		"%s: the board changed during all %d write attempts", what, decisionWriteAttempts)
}

// readyToWrite runs the test hook between a write's lookups and its write
// transaction (nil in production).
func (s *DecisionService) readyToWrite() {
	if s.beforeWrite != nil {
		s.beforeWrite()
	}
}

// catchUp brings the index up to date before a write's lookups (install it on
// a board that never had one, MTIX-219.43; index journal rows past the scan
// watermark or rebuild a stale index, MTIX-219.45) and returns the fence the
// lookups start from (MTIX-219.46). Writes only: reads never install or scan.
func (s *DecisionService) catchUp(ctx context.Context) (DecisionFence, error) {
	if err := s.store.CatchUpDecisionIndex(ctx); err != nil {
		return DecisionFence{}, fmt.Errorf("catch up decision index: %w", err)
	}
	f, err := s.store.DecisionFenceToken(ctx)
	if err != nil {
		return DecisionFence{}, fmt.Errorf("read decision fence: %w", err)
	}
	return f, nil
}
