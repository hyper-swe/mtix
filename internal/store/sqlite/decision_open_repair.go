// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
)

// NewForDiagnosis opens a store for a command that only diagnoses: a decision
// index that is behind is reported and refused, never repaired by the open.
func NewForDiagnosis(path string, logger *slog.Logger, configured DecisionTransports) (*Store, error) {
	return openStore(path, logger, defaultOpenRetry(), configured, true)
}

// indexDecisionGap brings an installed index up to date before the open
// returns: rows written above the watermark without indexing are indexed, and
// a stale identity or another projector version is rebuilt, in one transaction
// on the writer (ADR-008 section 3.3, gap indexing). The transaction has the
// guards of every other write: the free-space pre-flight and the fail-stop on a
// fatal I/O error (NFR-2.8). It says so in one log line with the count. A failed
// repair does not fail the open: the work stays pending and reads keep refusing.
func (s *Store) indexDecisionGap(ctx context.Context) {
	if !s.decisions.pending.Load() {
		return
	}
	entries, repaired := 0, false
	err := s.preflightWrite()
	if err == nil {
		err = s.classifyWriteError(s.withSchemaTx(ctx, func(tx *sql.Tx) error {
			var repairErr error
			entries, repaired, repairErr = s.repairDecisionIndex(ctx, tx)
			return repairErr
		}))
	}
	s.decisions.rebuilding.Store(false)
	if err != nil {
		s.logger.Warn("decision index not brought up to date on open; run mtix decisions reindex",
			slog.Any("error", err))
		return
	}
	s.decisions.pending.Store(false)
	if repaired {
		s.logger.Warn("decision index repaired on open", slog.Int("entries", entries))
	}
}

// repairDecisionIndex indexes the gap, or rebuilds, and reports how many journal
// entries that covered. repaired is false when there was nothing left to do.
func (s *Store) repairDecisionIndex(ctx context.Context, tx *sql.Tx) (entries int, repaired bool, err error) {
	work, err := decisionJournalWork(ctx, tx)
	if err != nil || (work != decisionScan && work != decisionRebuild) {
		return 0, false, err
	}
	count := `SELECT count(*) FROM sync_events
		WHERE rowid>(SELECT watermark_rowid FROM decision_index_meta WHERE id=1)`
	if work == decisionRebuild {
		count = `SELECT count(*) FROM sync_events`
	}
	if countErr := tx.QueryRowContext(ctx, count).Scan(&entries); countErr != nil {
		return 0, false, fmt.Errorf("count entries to index: %w", countErr)
	}
	start, err := s.prepareDecisionWrite(ctx, tx, work)
	if err != nil {
		return 0, false, err
	}
	if start.Valid {
		if err := s.localDecisionBaseline(ctx, tx, start.Int64); err != nil {
			return 0, false, err
		}
	}
	return entries, true, nil
}

// markDecisionIndexBehind makes reads of a read-only store refuse while its
// installed index is behind. Such a store never writes. A board without the
// index tables is left as it was. A probe that fails leaves the position
// unknown, so the next read checks again and reports what it cannot check.
func (s *Store) markDecisionIndexBehind(ctx context.Context) {
	tx, err := s.readDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		s.logger.Warn("decision index position not checked", slog.Any("error", err))
		s.decisions.pending.Store(true)
		return
	}
	defer func() { _ = tx.Rollback() }()
	work, err := inspectDecisionJournal(ctx, tx)
	if err != nil {
		s.logger.Warn("decision index position not checked", slog.Any("error", err))
		s.decisions.pending.Store(true)
		return
	}
	s.decisions.pending.Store(work == decisionScan || work == decisionRebuild)
}
