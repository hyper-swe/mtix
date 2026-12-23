// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrDecisionFenceMoved reports that a decision write's fence moved between
// the caller's lookups and its write transaction: a decision event it depends
// on was written meanwhile, so the caller must redo its lookups (MTIX-219.46).
var ErrDecisionFenceMoved = errors.New("decision index moved since the lookups")

// DecisionFence is the index position a decision write's lookups saw
// (MTIX-219.46). The lookups run on the reader pool, outside the write
// transaction, so another process can commit a decision in between. The write
// transaction (BEGIN IMMEDIATE, index current after maintenance) refuses with
// ErrDecisionFenceMoved when any decision event past Rowid was written by one
// of Authors or targets a Watch id, or the index was rebuilt since (Rebuilt).
//
// The check is conservative: such an event synced in from another replica
// also moves the fence, and the caller then redoes its lookups even
// though no local race happened.
type DecisionFence struct {
	Rowid       int64
	JournalTail int64 // deletes do not appear in decision_events
	Rebuilt     string
	Authors     []string
	Watch       []string
}

// DecisionFenceToken reads the index position on the reader pool: the last
// indexed decision, journal tail and rebuild stamp. Take it before the lookups.
func (s *Store) DecisionFenceToken(ctx context.Context) (DecisionFence, error) {
	var f DecisionFence
	err := s.readDB.QueryRowContext(ctx, `SELECT COALESCE((SELECT max(journal_rowid) FROM decision_events),0),
    COALESCE((SELECT max(rowid) FROM sync_events),0),
    COALESCE((SELECT rebuilt_at FROM decision_index_meta WHERE id=1),'')`).Scan(&f.Rowid, &f.JournalTail, &f.Rebuilt)
	if err != nil {
		return DecisionFence{}, fmt.Errorf("read decision fence: %w", err)
	}
	return f, nil
}

// checkDecisionFence runs inside the write transaction, after maintenance has
// brought the index up to date with every committed journal row.
func checkDecisionFence(ctx context.Context, tx *sql.Tx, f *DecisionFence) error {
	if f == nil {
		return nil
	}
	ids, err := hexIDList(f.Watch)
	if err != nil {
		return err
	}
	authors, err := hexIDList(f.Authors)
	if err != nil {
		return err
	}
	var moved bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM decision_events WHERE journal_rowid>?
    AND (author IN (SELECT CAST(unhex(value) AS TEXT) FROM json_each(?))
    OR decision_id IN (SELECT CAST(unhex(value) AS TEXT) FROM json_each(?))))
    OR EXISTS(SELECT 1 FROM sync_events WHERE rowid>? AND op_type='delete')
    OR COALESCE((SELECT rebuilt_at FROM decision_index_meta WHERE id=1),'')<>?`, f.Rowid, authors, ids, f.JournalTail, f.Rebuilt).Scan(&moved); err != nil {
		return fmt.Errorf("check decision fence: %w", err)
	}
	if moved {
		return ErrDecisionFenceMoved
	}
	return nil
}
