// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"fmt"
)

// DecisionIndexRebuilder is the optional store capability behind
// DecisionService.Reindex: a store that keeps a derived decision index.
type DecisionIndexRebuilder interface {
	// ReindexDecisions rebuilds the derived decision index from the journal.
	ReindexDecisions(ctx context.Context) error
}

// Reindex rebuilds the local decision index from the synced journal
// (ADR-008 section 5.5). The index is derived data: no decision changes.
// Returns INVALID_INPUT when the store keeps no rebuildable index.
func (s *DecisionService) Reindex(ctx context.Context) error {
	rb, ok := s.store.(DecisionIndexRebuilder)
	if !ok {
		return decisionFail(DecisionInvalidInput, "", "this store keeps no decision index to rebuild")
	}
	if err := rb.ReindexDecisions(ctx); err != nil {
		return fmt.Errorf("reindex decisions: %w", err)
	}
	return nil
}

// ReindexDecisions implements DecisionIndexRebuilder.
func (a *SQLiteDecisionStore) ReindexDecisions(ctx context.Context) error {
	return a.st.ReindexDecisions(ctx)
}
