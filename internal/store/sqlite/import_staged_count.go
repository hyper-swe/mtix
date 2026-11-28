// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hyper-swe/mtix/internal/model"
)

// StagedDryRun is the outcome of DryRunStaged.
type StagedDryRun struct {
	// Changes counts the rows the import would add, change or delete (zero:
	// the import changes nothing and needs no backup).
	Changes int64
	// StoreChecksum is the export checksum of the store read at the start of
	// the dry run, for IfStoreUnchanged.
	StoreChecksum string
}

// DryRunStaged is countImportChanges for a staged export (MTIX-2.3.2.3.1,
// FR-7.8): it reads the checksum of the store and counts what the import would
// change, comparing the staged rows with the store by indexed lookups, in
// memory bounded by one node, without applying anything. plannedMoves is the
// number of local tasks the plan renumbers first (each is a change).
//
// The count is zero exactly when the import changes nothing, and never lower
// than the number of rows that differ; it does not reproduce the changed-row
// total of an applied import, which also counts the rows the store's triggers
// write. A merge counts a file row that differs from the local row as a change
// even where the merge keeps the local row, so the backup is never skipped for
// an import that writes, and a replace counts every row it deletes and writes.
// It runs in a transaction it rolls back, as countImportChanges does.
func (s *Store) DryRunStaged(ctx context.Context, st *StagedExport, mode ImportMode, plannedMoves int) (StagedDryRun, error) {
	if st == nil {
		return StagedDryRun{}, fmt.Errorf("staged import is nil: %w", model.ErrInvalidInput)
	}
	var out StagedDryRun
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		sum, err := s.storeChecksumTx(ctx, tx)
		if err != nil {
			return fmt.Errorf("read the store before the import: %w", err)
		}
		rows, err := s.countRowChanges(ctx, tx, st, mode)
		if err != nil {
			return err
		}
		extra, err := s.countHistoryAndInbox(ctx, tx, st)
		if err != nil {
			return err
		}
		out = StagedDryRun{Changes: rows + extra + int64(plannedMoves), StoreChecksum: sum}
		return errDryRun
	})
	if !errors.Is(err, errDryRun) {
		return StagedDryRun{}, err
	}
	return out, nil
}

// countRowChanges counts the node, dependency, agent and session rows of the
// import: a replace deletes the live rows and writes the file's; a merge writes
// the nodes that are new or differ and the dependencies that are new.
func (s *Store) countRowChanges(ctx context.Context, tx *sql.Tx, st *StagedExport, mode ImportMode) (int64, error) {
	if mode == ImportModeReplace {
		return s.countReplaceRows(ctx, tx, st)
	}
	nodes, err := s.countMergedNodes(ctx, tx, st)
	if err != nil {
		return 0, err
	}
	deps, err := s.countNewDeps(ctx, tx, st)
	return nodes + deps, err
}

// countReplaceRows counts the live rows a replace deletes (agents, sessions,
// dependencies, nodes and counters) and the file's rows it writes.
func (s *Store) countReplaceRows(ctx context.Context, tx *sql.Tx, st *StagedExport) (int64, error) {
	total := int64(st.NodeCount()+st.counts[stageDeps]) + int64(len(st.Header.Agents)+len(st.Header.Sessions))
	for _, count := range []func(context.Context, *sql.Tx) (int64, error){
		func(ctx context.Context, tx *sql.Tx) (int64, error) { return stagedCount(ctx, tx, liveCountNodesSQL) },
		func(ctx context.Context, tx *sql.Tx) (int64, error) { return stagedCount(ctx, tx, liveCountDepsSQL) },
		func(ctx context.Context, tx *sql.Tx) (int64, error) { return stagedCount(ctx, tx, liveCountAgentsSQL) },
		func(ctx context.Context, tx *sql.Tx) (int64, error) {
			return stagedCount(ctx, tx, liveCountSessionsSQL)
		},
		func(ctx context.Context, tx *sql.Tx) (int64, error) {
			return stagedCount(ctx, tx, liveCountSequencesSQL)
		},
	} {
		n, err := count(ctx, tx)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// stagedCount runs a row-count statement (a constant of import_staged_sql.go).
func stagedCount(ctx context.Context, tx *sql.Tx, query string) (int64, error) {
	var n int64
	if err := tx.QueryRowContext(ctx, query).Scan(&n); err != nil {
		return 0, fmt.Errorf("count the store's rows: %w", err)
	}
	return n, nil
}

// countMergedNodes counts the staged nodes the store lacks or holds with other
// content.
func (s *Store) countMergedNodes(ctx context.Context, tx *sql.Tx, st *StagedExport) (int64, error) {
	var changed int64
	err := st.eachStagedNode(ctx, st.db, func(_ int, n *exportNode) error {
		local, err := scanExportNode(tx.QueryRowContext(ctx, liveNodeByIDSQL, n.ID))
		if errors.Is(err, sql.ErrNoRows) {
			changed++
			return nil
		}
		if err != nil {
			return fmt.Errorf("read local node %s: %w", n.ID, err)
		}
		canonicalizeNodeType(&local)
		differs, err := nodeContentDiffers(n, &local)
		if differs {
			changed++
		}
		return err
	})
	return changed, err
}

// nodeContentDiffers reports whether the file's node and the local node differ
// in any exported column but their history (which has its own count). The file's
// node_type is normalized to the depth-derived value, as the import writes it.
func nodeContentDiffers(file, local *exportNode) (bool, error) {
	f := *file
	canonicalizeNodeType(&f)
	f.History, local.History = nil, nil
	a, err := json.Marshal(&f)
	if err != nil {
		return false, fmt.Errorf("compare node %s: %w", file.ID, err)
	}
	b, err := json.Marshal(local)
	if err != nil {
		return false, fmt.Errorf("compare node %s: %w", file.ID, err)
	}
	return !bytes.Equal(a, b), nil
}

// countNewDeps counts the staged dependencies the store lacks.
func (s *Store) countNewDeps(ctx context.Context, tx *sql.Tx, st *StagedExport) (int64, error) {
	var added int64
	err := st.eachStagedRow(ctx, stageDeps, func(body []byte) error {
		d, decodeErr := decodeStaged[exportDep](body, "dependency")
		if decodeErr != nil {
			return decodeErr
		}
		missing, lookupErr := absent(ctx, tx, liveDepSQL, d.FromID, d.ToID, d.DepType)
		if missing {
			added++
		}
		return lookupErr
	})
	return added, err
}

// countHistoryAndInbox counts the staged history entries (on nodes, and
// top-level) and inbox events the store lacks: both modes union them in.
func (s *Store) countHistoryAndInbox(ctx context.Context, tx *sql.Tx, st *StagedExport) (int64, error) {
	nodes, err := countNodeHistory(ctx, tx, st)
	if err != nil {
		return 0, err
	}
	orphans, err := countOrphanHistory(ctx, tx, st)
	if err != nil {
		return 0, err
	}
	inbox, err := countInboxEvents(ctx, tx, st)
	return nodes + orphans + inbox, err
}

// countNodeHistory counts the entries on staged nodes that the import would add.
func countNodeHistory(ctx context.Context, tx *sql.Tx, st *StagedExport) (int64, error) {
	var added int64
	err := st.eachStagedNode(ctx, st.db, func(_ int, n *exportNode) error {
		for _, e := range n.History {
			missing, lookupErr := newHistoryEntry(ctx, tx, e)
			if lookupErr != nil {
				return lookupErr
			}
			if missing {
				added++
			}
		}
		return nil
	})
	return added, err
}

// countOrphanHistory counts the top-level staged entries that the import would add.
func countOrphanHistory(ctx context.Context, tx *sql.Tx, st *StagedExport) (int64, error) {
	var added int64
	err := st.eachStagedRow(ctx, stageHistory, func(body []byte) error {
		e, decodeErr := decodeStaged[exportHistoryEntry](body, "history entry")
		if decodeErr != nil {
			return decodeErr
		}
		missing, lookupErr := newHistoryEntry(ctx, tx, e)
		if missing {
			added++
		}
		return lookupErr
	})
	return added, err
}

// countInboxEvents counts the inbox events of the journal the store lacks.
func countInboxEvents(ctx context.Context, tx *sql.Tx, st *StagedExport) (int64, error) {
	if st.Header.InboxJournal == nil {
		return 0, nil
	}
	var added int64
	for _, e := range st.Header.InboxJournal.Events {
		missing, err := absent(ctx, tx, liveInboxEventSQL, e.EventID)
		if err != nil {
			return 0, err
		}
		if missing {
			added++
		}
	}
	return added, nil
}

// newHistoryEntry reports whether the import would add entry e: the union
// skips an entry keyed by a legacy dot id, and one whose id the store holds. It
// counts the entries the union may skip for another reason (a retention cutoff,
// the clock-skew limit) as added: a count that is high is safe.
func newHistoryEntry(ctx context.Context, tx *sql.Tx, e exportHistoryEntry) (bool, error) {
	if isLegacyHistoryKey(e.TaskUID) {
		return false, nil
	}
	return absent(ctx, tx, liveHistoryEntrySQL, e.ID)
}

// absent reports whether the lookup query (a constant of import_staged_sql.go)
// finds no row for args.
func absent(ctx context.Context, tx *sql.Tx, query string, args ...any) (bool, error) {
	var found int
	err := tx.QueryRowContext(ctx, query, args...).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("look up the store's row: %w", err)
	}
	return false, nil
}
