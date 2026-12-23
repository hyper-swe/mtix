// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/hyper-swe/mtix/internal/model"
)

// SetDecisionIndexSpanForTest installs the span opened around every
// decision-index write (MTIX-219.12). The test owns the clock.
func SetDecisionIndexSpanForTest(s *Store, f func() (stop func())) { s.decisionIndexSpan = f }

// InspectDecisionJournalForTest runs the journal identity check (ADR-008
// §3.3: watermark row and the decision_events anti-join) in a read snapshot.
func InspectDecisionJournalForTest(ctx context.Context, s *Store) error {
	tx, err := s.readDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	work, err := inspectDecisionJournal(ctx, tx)
	if err != nil {
		return err
	}
	if work != decisionCurrent {
		return fmt.Errorf("decision journal identity check: work %d, want current", work)
	}
	return nil
}

// CreateNodesInOneTxForTest creates fixed-ID nodes through the same path as
// CreateNode, in one write transaction (MTIX-219.12 bulk fixture).
func CreateNodesInOneTxForTest(ctx context.Context, s *Store, nodes []*model.Node) error {
	for _, n := range nodes {
		if err := n.Validate(); err != nil {
			return err
		}
		if err := ensureCreateNodeUID(n); err != nil {
			return err
		}
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		for _, n := range nodes {
			if err := s.createNodeTx(ctx, tx, n, ""); err != nil {
				return err
			}
		}
		return nil
	})
}

// DecisionIndexRowsForTest counts the derived decision cards (MTIX-219.12).
func DecisionIndexRowsForTest(ctx context.Context, s *Store) (n int, err error) {
	err = s.readDB.QueryRowContext(ctx, "SELECT count(*) FROM decision_index").Scan(&n)
	return n, err
}

// ApplyWithoutDecisionIndexForTest replays a foreign event with normal
// history, deduplication and clocks but without decision projection.
func ApplyWithoutDecisionIndexForTest(ctx context.Context, s *Store, tx *sql.Tx, event *model.SyncEvent) error {
	scope := historyScope{id: replayTarget(ctx, tx, event), actor: event.AuthorID, origin: model.HistoryOriginHub, eventID: event.EventID}
	a := syncApplier{clock: clockOrDefault(s.clock), store: s}
	return s.inTxHistory(ctx, tx, scope, func() error {
		return a.applyWithDispatch(ctx, tx, event, a.dispatchWithLWW)
	})
}

// WithoutDecisionMaintenanceForTest is only for the private control board.
func WithoutDecisionMaintenanceForTest(s *Store) { s.decisions.ready = false }
