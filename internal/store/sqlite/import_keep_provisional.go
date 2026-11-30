// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/hyper-swe/mtix/internal/model"
)

// Keeping a relay-carried provisional id (ADR-003 Addendum C rule 1, FR-21 §7).
// With ImportReconcileOptions.KeepProvisional an import renumbers no incoming
// provisional node, so the id a relay peer minted is the id every peer holds.
// The one thing that can still go wrong is a DIFFERENT local task already
// holding that id (a uid-tailed id makes this a crafted or corrupt file, not a
// race): the import is then rejected as a uid conflict, as a clean id held by
// a different task is, and neither task is renumbered or overwritten.

// localUIDAt returns the uid of the local node with id, and whether one exists.
// A node with no uid reports "" (the merge's own identity rules decide it).
func (s *Store) localUIDAt(ctx context.Context, id string) (string, bool, error) {
	var uid string
	// The uid of the local node holding this id, soft-deleted rows included
	// (a deleted row still owns its id).
	err := s.readDB.QueryRowContext(ctx,
		`SELECT COALESCE(uid, '') FROM nodes WHERE id = ? LIMIT 1`, id).Scan(&uid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read the uid of local node %s: %w", id, err)
	}
	return uid, true, nil
}

// heldByOtherTask reports whether the local store holds the provisional id of
// the incoming node (uid, id) under a different uid.
func (s *Store) heldByOtherTask(ctx context.Context, uid, id string) (bool, error) {
	if uid == "" || !model.IsProvisional(id) {
		return false, nil
	}
	localUID, found, err := s.localUIDAt(ctx, id)
	if err != nil {
		return false, err
	}
	return found && localUID != "" && localUID != uid, nil
}

// refuseHeldProvisional records a uid conflict for every incoming provisional
// node whose id a different local task holds, when opts.KeepProvisional is set.
// The caller rejects the import when a conflict was recorded.
func (s *Store) refuseHeldProvisional(
	ctx context.Context, data *ExportData, opts ImportReconcileOptions, report *ImportReconcileReport,
) error {
	if !opts.KeepProvisional {
		return nil
	}
	for i := range data.Nodes {
		n := &data.Nodes[i]
		held, err := s.heldByOtherTask(ctx, n.UID, n.ID)
		if err != nil {
			return err
		}
		if held {
			report.Conflicts = append(report.Conflicts, ImportUIDConflict{
				UID: n.UID, ImportPath: n.ID, LocalPath: n.ID, Kind: ConflictLocalUIDMismatch,
			})
		}
	}
	return nil
}

// refuseHeldProvisional is the staged plan's equivalent of
// Store.refuseHeldProvisional: the same conflicts, recorded in the plan.
func (p *ImportPlan) refuseHeldProvisional(ctx context.Context) error {
	if !p.opts.KeepProvisional {
		return nil
	}
	for ord := 0; ord < p.st.NodeCount(); ord++ {
		n, err := p.incomingAt(ctx, ord)
		if err != nil {
			return err
		}
		held, err := p.s.heldByOtherTask(ctx, n.uid, n.id)
		if err != nil {
			return err
		}
		if held {
			if err := p.add(ctx, secConflict, reportRow{
				c: [5]string{n.uid, n.id, n.id}, n: int(ConflictLocalUIDMismatch)}); err != nil {
				return err
			}
		}
	}
	return nil
}
