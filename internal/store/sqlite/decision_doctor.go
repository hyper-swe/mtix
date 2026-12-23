// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"fmt"
)

// DecisionIndexStale inspects the committed snapshot only. A pre-decisions
// store needs no repair. Journal entries past the watermark that were not
// indexed make the index stale, as a pending rebuild does.
func (s *Store) DecisionIndexStale(ctx context.Context) (bool, error) {
	tx, err := s.readDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("begin decision index inspection: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	work, err := inspectDecisionJournal(ctx, tx)
	if err != nil {
		return false, fmt.Errorf("inspect decision index: %w", err)
	}
	return work == decisionScan || work == decisionRebuild, nil
}
