// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"fmt"
)

// CatchUpDecisionIndex brings the decision index up to date with the journal
// before a raise's lookups: it installs and fills the index on a board that
// never had one (a 0.5.x-born board before this build's first write,
// MTIX-219.43), on an installed board it indexes the journal rows past the
// scan watermark, and it rebuilds an index whose identity no longer matches
// the journal (the watermark row or an indexed event is gone) (MTIX-219.45),
// so a raise sees every request in the journal. Only a write can install or
// scan the index. A current index needs no work.
func (s *Store) CatchUpDecisionIndex(ctx context.Context) error {
	behind, err := s.decisionIndexBehind(ctx)
	if err != nil || !behind {
		return err
	}
	// Every write transaction installs, rebuilds or scans before its own change
	// (maintainDecisions), but from the writer's cached probe, which stays
	// "current" across the writer's own commits, so it would miss journal rows
	// that this writer appended without a scan. No write path does that today;
	// as a guard, probe again in this transaction, uncached.
	return s.withLocalTx(ctx, func(tx *sql.Tx) error {
		work, err := inspectDecisionJournal(ctx, tx)
		if err != nil {
			return err
		}
		start, err := s.prepareDecisionWrite(ctx, tx, work)
		if err != nil || !start.Valid {
			return err
		}
		return s.localDecisionBaseline(ctx, tx, start.Int64)
	})
}

// decisionIndexBehind reports, on the reader pool, whether the index is
// missing, stale or behind the journal tail, by the writer's own identity
// probe (inspectDecisionJournal).
func (s *Store) decisionIndexBehind(ctx context.Context) (bool, error) {
	tx, err := s.readDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("check decision index position: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	work, err := inspectDecisionJournal(ctx, tx)
	if err != nil {
		return false, fmt.Errorf("check decision index position: %w", err)
	}
	return work != decisionCurrent, nil
}
