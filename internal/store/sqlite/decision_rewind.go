// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"fmt"
)

// invalidateDecisionProjection coalesces import drops and restored inserts.
// The owning transaction rebuilds once, after the final journal mutation.
func invalidateDecisionProjection(ctx context.Context, tx *sql.Tx) error {
	// Version zero is an untrusted projection in both current and older projectors.
	if _, err := tx.ExecContext(ctx, "UPDATE decision_index_meta SET projector_version=0 WHERE id=1 AND projector_version<>0"); err != nil {
		return fmt.Errorf("invalidate decision projection: %w", err)
	}
	return nil
}

// finishDecisionRewrite handles changes to effective delete facts as well as
// explicit invalidation. Status-only changes leave the projection current.
func (s *Store) finishDecisionRewrite(ctx context.Context, tx *sql.Tx) error {
	var stale bool
	// Read only the transaction's invalidation flag, without an all-event identity check.
	if err := tx.QueryRowContext(ctx, "SELECT projector_version<>? FROM decision_index_meta WHERE id=1", decisionProjectorVersion).Scan(&stale); err != nil {
		return fmt.Errorf("read decision rewrite flag: %w", err)
	}
	if stale {
		return s.rebuildDecisions(ctx, tx)
	}
	return nil
}
