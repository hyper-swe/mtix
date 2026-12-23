// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// DecisionPosition names one row of the local journal by its row number and
// its event id (MTIX-219.68). Rows are committed in row order, so everything
// up to a position is a fixed set until the journal itself is rewritten.
type DecisionPosition struct {
	Row     int64
	EventID string
}

// Both statements find their rows by the journal's row number
// (TestDecisionPositionQueries_SearchByRowNumber).
const (
	decisionPositionSQL = `SELECT rowid, event_id FROM sync_events
		WHERE rowid <= COALESCE((SELECT watermark_rowid FROM decision_index_meta WHERE id=1), 9223372036854775807)
		ORDER BY rowid DESC LIMIT 1`
	holdsDecisionPositionSQL = `SELECT EXISTS(SELECT 1 FROM sync_events WHERE rowid=? AND event_id=?)`
	// One row by its key; none while the index waits for a rebuild.
	decisionRewriteStampSQL = `SELECT COALESCE(rebuilt_at, 'never rebuilt') FROM decision_index_meta WHERE id=1 AND projector_version=?`
)

// DecisionPosition returns the last journal row the decision index covers. A
// rename removes the index identity row until the next write; the cards then
// still stand for the whole journal, so its last row is the position. A board
// without a journal or without decision tables has the zero position.
func (s *Store) DecisionPosition(ctx context.Context) (DecisionPosition, error) {
	var p DecisionPosition
	err := s.readDB.QueryRowContext(ctx, decisionPositionSQL).Scan(&p.Row, &p.EventID)
	if errors.Is(err, sql.ErrNoRows) {
		return DecisionPosition{}, nil
	}
	if err != nil {
		return DecisionPosition{}, s.decisionSetReadErr(ctx, "read decision position", err)
	}
	return p, nil
}

// HoldsDecisionPosition reports whether the journal still has p's event at p's
// row. Discarding or copying the journal can give the row number to another
// event, and a position taken before that says nothing any more.
func (s *Store) HoldsDecisionPosition(ctx context.Context, p DecisionPosition) (bool, error) {
	var held bool
	err := s.readDB.QueryRowContext(ctx, holdsDecisionPositionSQL, p.Row, p.EventID).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("check decision position: %w", err)
	}
	return held, nil
}

// DecisionRewriteStamp names the current build of the decision index. Every
// change of a decision text in the journal marks the index as untrusted
// (trigger decision_comment_changed), and the rebuild that follows gives a new
// stamp; added events leave it alone. It is empty from the change to the
// rebuild, and on a board without decision tables: a second change in that time
// would not show, so nothing may be kept under it.
func (s *Store) DecisionRewriteStamp(ctx context.Context) (string, error) {
	var stamp string
	err := s.readDB.QueryRowContext(ctx, decisionRewriteStampSQL, decisionProjectorVersion).Scan(&stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", s.decisionSetReadErr(ctx, "read decision rewrite stamp", err)
	}
	return stamp, nil
}
