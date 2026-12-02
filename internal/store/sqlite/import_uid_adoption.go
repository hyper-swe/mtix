// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"fmt"
)

// ImportUIDAdoption is one local task that a merge import gives the file's
// uid (MTIX-95.31.6, FR-7.8): the file holds the same id under another uid,
// and the two count as one task (differentIdentity), so the local task
// takes the file's uid. Two different tasks that the identity rule cannot
// tell apart (two clones created the id in the same second, and at least
// one clone assigned its uid after the task was created: at upgrade, or as
// a backfill uid on import or open, as for a task whose create event its
// event log lacks, for example created before 0.2) are adopted too: the
// titles are the sign, and the backup taken before the merge holds the
// local task.
type ImportUIDAdoption struct {
	// ID is the id both copies hold.
	ID string `json:"id"`
	// LocalUID is the uid the local task gives up; empty when it had none,
	// shown as (new): the merge gave it a backfill uid first.
	LocalUID string `json:"local_uid"`
	// FileUID is the uid the local task takes from the file.
	FileUID string `json:"file_uid"`
	// LocalTitle is the title of the local copy before the merge.
	LocalTitle string `json:"local_title"`
	// FileTitle is the title of the file's copy.
	FileTitle string `json:"file_title"`
	// SameSecond is true when the two titles differ and another task under
	// the same parent, created in the same second, also holds another uid
	// and another title in the file: the clones may have numbered the
	// siblings differently, so adopting overwrites one task with another,
	// and a merge needs confirmation for it (MTIX-95.31.19.15, swapSuspect).
	SameSecond bool `json:"same_second,omitempty"`
}

// localIdentity is what the adoption plan reads of one local node.
type localIdentity struct{ id, uid, title, project, createdAt string }

// planUIDAdoptions records in report.UIDAdoptions every local task a merge
// import will give the file's uid (MTIX-95.31.6, FR-7.8), as the merge
// writes it (mergeImportNode): a file node that carries a uid, at an id
// where a local node holding another uid, or none, ends once the planned
// moves and renumbers (report.Moved, report.LocalRenumbers) are applied.
// Run after every rewrite of the file (re-stamps and provisional
// renumbers), so the ids and uids are the ones written. A replace adopts
// nothing: it writes the file's store. Nothing is written.
func (s *Store) planUIDAdoptions(ctx context.Context, data *ExportData, mode ImportMode,
	report *ImportReconcileReport) error {
	if mode != ImportModeMerge {
		return nil
	}
	local, err := s.loadLocalIdentities(ctx)
	if err != nil {
		return err
	}
	at := finalIdentities(local, report)
	batch := make(map[string]int) // same-second batch key -> adoptions counted in it (swapBatch.counts)
	var batches []swapBatch       // the batch of each adoption added below
	first := len(report.UIDAdoptions)
	for i := range data.Nodes {
		f := &data.Nodes[i]
		l, held := at[f.ID]
		if f.UID == "" || !held || l.uid == f.UID {
			continue
		}
		report.UIDAdoptions = append(report.UIDAdoptions, ImportUIDAdoption{
			ID: f.ID, LocalUID: l.uid, FileUID: f.UID, LocalTitle: l.title, FileTitle: f.Title,
		})
		b := batchOf(f.Project, f.ParentID, pairSide{l.createdAt, l.title}, pairSide{f.CreatedAt, f.Title})
		batches = append(batches, b)
		if b.counts() {
			batch[b.key]++
		}
	}
	for i, b := range batches { // MTIX-95.31.19.15: flag the pairs swapSuspect names
		report.UIDAdoptions[first+i].SameSecond = b.flagged(batch[b.key])
	}
	return nil
}

// finalIdentities indexes the local nodes by the id each ends at once the
// planned moves and renumbers (report.Moved, report.LocalRenumbers) are
// applied.
func finalIdentities(local []localIdentity, report *ImportReconcileReport) map[string]localIdentity {
	moved := make(map[string]string, len(report.Moved)+len(report.LocalRenumbers))
	for _, list := range [][]ImportRemapEntry{report.Moved, report.LocalRenumbers} {
		for _, m := range list {
			moved[m.OldPath] = m.NewPath
		}
	}
	at := make(map[string]localIdentity, len(local))
	for _, l := range local {
		final := l.id
		if newID, ok := moved[l.id]; ok {
			final = newID
		}
		at[final] = l
	}
	return at
}

// sameSecondPairs lists the adoptions swapSuspect flagged, in report order
// (MTIX-95.31.19.15).
func sameSecondPairs(adoptions []ImportUIDAdoption) []sameSecondPair {
	var pairs []sameSecondPair
	for _, a := range adoptions {
		if a.SameSecond {
			pairs = append(pairs, sameSecondPair{id: a.ID, localTitle: a.LocalTitle, fileTitle: a.FileTitle})
		}
	}
	return pairs
}

// loadLocalIdentities reads the id, uid and title of every local node,
// soft-deleted ones included: a merge adopts a uid for them too.
func (s *Store) loadLocalIdentities(ctx context.Context) ([]localIdentity, error) {
	// Every local node's id, uid and title, deleted rows included.
	// The project and creation time place a task in its same-second batch
	// (swapSuspect, MTIX-95.31.19.15).
	rows, err := s.readDB.QueryContext(ctx,
		`SELECT id, COALESCE(uid, ''), title, project, COALESCE(created_at, '') FROM nodes`)
	if err != nil {
		return nil, fmt.Errorf("read the local nodes for the uid adoptions: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			s.logger.Error("failed to close uid adoption rows", "error", closeErr)
		}
	}()
	var nodes []localIdentity
	for rows.Next() {
		var n localIdentity
		if err := rows.Scan(&n.id, &n.uid, &n.title, &n.project, &n.createdAt); err != nil {
			return nil, fmt.Errorf("read the local nodes for the uid adoptions: %w", err)
		}
		nodes = append(nodes, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the local nodes for the uid adoptions: %w", err)
	}
	return nodes, nil
}
