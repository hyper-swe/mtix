// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/hyper-swe/mtix/internal/model"
)

// applyLocalRenumbers moves the planned local nodes inside the import's
// transaction tx, before the file's nodes are written (MTIX-95.31.4),
// through the renumber path RenumberSubtree uses (renumberSubtreeTx). Every
// planned node must still hold its uid at its planned id; otherwise the
// store changed after the plan, the import fails with ErrConflict and the
// transaction writes nothing. The nodes move in two passes, parents first,
// each found by its uid: first to a temporary number above every number in
// use, then to its final number, which must give the planned id. So moves
// that trade ids (two tasks the file swapped) never meet an occupied id.
// The temporary numbers do not stay in the counters (restoreRenumberCounters).
func applyLocalRenumbers(ctx context.Context, tx *sql.Tx, w localWrites) error {
	if err := stampNewUIDs(ctx, tx, w.stamps); err != nil { // MTIX-95.31.9
		return err
	}
	moves := w.moves
	if len(moves) == 0 {
		return nil
	}
	for _, m := range moves {
		id, err := idOfUID(ctx, tx, m.uid)
		if err != nil {
			return err
		}
		if id != m.oldID {
			return fmt.Errorf("renumber local task %s: it is now %s; the store changed after the import "+
				"was planned, run the import again: %w", m.oldID, id, model.ErrConflict)
		}
	}
	before, err := snapshotCounters(ctx, tx)
	if err != nil {
		return err
	}
	base, err := temporarySeqBase(ctx, tx, moves)
	if err != nil {
		return err
	}
	for i, m := range moves {
		if err := moveByUID(ctx, tx, m.uid, base+i, ""); err != nil {
			return err
		}
	}
	for _, m := range moves {
		if err := moveByUID(ctx, tx, m.uid, m.seq, m.newID); err != nil {
			return err
		}
	}
	return restoreRenumberCounters(ctx, tx, before)
}

// idOfUID returns the id of the one node (live or soft-deleted) that holds
// uid; none, or more than one, is ErrConflict.
func idOfUID(ctx context.Context, tx *sql.Tx, uid string) (string, error) {
	var count int
	var id string
	// How many nodes hold uid, and one of their ids. "uid <> ''" lets the
	// partial idx_nodes_uid serve it (MTIX-95.47); every planned move has a
	// uid (stampMissingUIDs), so the term drops no match.
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(MIN(id), '') FROM nodes WHERE uid = ? AND uid <> ''`, uid,
	).Scan(&count, &id); err != nil {
		return "", fmt.Errorf("find the node with uid %s: %w", uid, err)
	}
	if count != 1 {
		return "", fmt.Errorf("renumber the local task with uid %s: %d nodes hold it; the store changed after "+
			"the import was planned, run the import again: %w", uid, count, model.ErrConflict)
	}
	return id, nil
}

// temporarySeqBase returns a number above every number the store and the
// moves use: the first temporary number applyLocalRenumbers moves nodes to.
func temporarySeqBase(ctx context.Context, tx *sql.Tx, moves []localRenumber) (int, error) {
	var highest int
	// The highest number any node holds.
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM nodes`).Scan(&highest); err != nil {
		return 0, fmt.Errorf("read the highest node number: %w", err)
	}
	for _, m := range moves {
		highest = max(highest, m.seq)
	}
	return highest + 1, nil
}

// moveByUID moves the node holding uid, with its subtree, to number seq
// under its current parent. When want is set, the node's new id must be
// want, or the store changed after the plan (ErrConflict).
func moveByUID(ctx context.Context, tx *sql.Tx, uid string, seq int, want string) error {
	id, err := idOfUID(ctx, tx, uid)
	if err != nil {
		return err
	}
	var target renumberTarget
	// The node's project, parent and number, deleted rows included.
	if err := tx.QueryRowContext(ctx,
		`SELECT project, COALESCE(parent_id, ''), seq FROM nodes WHERE id = ?`, id,
	).Scan(&target.project, &target.parentID, &target.seq); err != nil {
		return fmt.Errorf("renumber local task %s: %w", id, err)
	}
	if newID := model.BuildID(target.project, target.parentID, seq); want != "" && newID != want {
		return fmt.Errorf("renumber local task %s: it would land at %s, not the planned %s; the store changed "+
			"after the import was planned, run the import again: %w", id, newID, want, model.ErrConflict)
	}
	if err := renumberSubtreeTx(ctx, tx, id, target, seq); err != nil {
		return fmt.Errorf("renumber local task %s to number %d: %w", id, seq, err)
	}
	return nil
}
