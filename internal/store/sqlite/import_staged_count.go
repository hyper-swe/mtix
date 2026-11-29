// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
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
	// the import writes nothing and needs no backup). It is a count of rows,
	// not countImportChanges' total_changes (see DryRunStaged).
	Changes int64
	// StoreChecksum is the export checksum of the store read at the start of
	// the dry run, for IfStoreUnchanged.
	StoreChecksum string
}

// DryRunStaged is the staged equivalent of countImportChanges
// (import_checks.go; MTIX-2.3.2.3.1, FR-7.8): it reads the checksum of the store
// and counts what the import would change, comparing the staged rows with the
// store by indexed lookups, in memory bounded by one node, without applying
// anything. plannedMoves is the number of local tasks the plan renumbers first
// (each is a change).
//
// The count is zero exactly when the in-memory import would change nothing, that
// is when countImportChanges is zero (pinned over every case of
// TestDryRunStaged_ZeroExactlyWhenTheInMemoryCountIsZero and of
// TestDryRunStaged_HistoryTheUnionSkipsCountsNothing): a merge counts a node
// only where mergeImportNode writes it (the content hash differs, or the
// annotations or activity grow, or a uid is adopted, or the node's workflow
// values differ), so a node that only differs in status-neutral columns under an
// equal content hash counts nothing; it counts a history entry only where the
// union stores it, so an entry the union skips (dated past the clock-skew limit,
// trimmed by a local retention cutoff, a malformed retention marker, a legacy
// key, an event key the store or the file already holds, an id the file repeats
// with other content) counts nothing; and a replace counts the rows of the store
// and of the file, a row both hold once. Where non-zero it counts each changed,
// added or removed node, dependency and history entry exactly once; it is NOT
// equal to countImportChanges, which reads SQLite's total_changes and so also
// counts the rows the search index and the progress roll-up write, which cannot
// be known without running the writes (MTIX-2.3.2.3.2 settles the number). It
// runs in a transaction it rolls back, as countImportChanges does, and refuses
// the same colliding inbox journal first.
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
		// applyDryImport checks the inbox journal before it writes anything.
		if collideErr := checkInboxJournalCollisions(ctx, tx, st.Header.InboxJournal); collideErr != nil {
			return collideErr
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

// countReplaceRows counts the rows a replace touches (agents, sessions,
// dependencies, nodes and counters), each once: a row the store and the file
// both hold is deleted and written again, one change, not two.
func (s *Store) countReplaceRows(ctx context.Context, tx *sql.Tx, st *StagedExport) (int64, error) {
	nodes, err := unionCount(ctx, tx, liveCountNodesSQL, st.NodeCount(), func(c *survivors) error {
		return st.eachStagedNode(ctx, st.db, func(_ int, n *exportNode) error { return c.note(liveNodeHasSQL, n.ID) })
	})
	if err != nil {
		return 0, err
	}
	deps, err := unionCount(ctx, tx, liveCountDepsSQL, st.counts[stageDeps], func(c *survivors) error {
		return st.eachStagedRow(ctx, stageDeps, func(body []byte) error {
			d, decodeErr := decodeStaged[exportDep](body, "dependency")
			if decodeErr != nil {
				return decodeErr
			}
			return c.note(liveDepSQL, d.FromID, d.ToID, d.DepType)
		})
	})
	if err != nil {
		return 0, err
	}
	header, err := countHeaderUnion(ctx, tx, st)
	if err != nil {
		return 0, err
	}
	sequences, err := stagedCount(ctx, tx, liveCountSequencesSQL) // rebuilt from the file, never carried by it
	return nodes + deps + header + sequences, err
}

// countHeaderUnion counts the agents and sessions of the store and of the file's
// header, each once.
func countHeaderUnion(ctx context.Context, tx *sql.Tx, st *StagedExport) (int64, error) {
	agents, err := unionCount(ctx, tx, liveCountAgentsSQL, len(st.Header.Agents), func(c *survivors) error {
		for _, a := range st.Header.Agents {
			if noteErr := c.note(liveAgentSQL, a.AgentID); noteErr != nil {
				return noteErr
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	sessions, err := unionCount(ctx, tx, liveCountSessionsSQL, len(st.Header.Sessions), func(c *survivors) error {
		for _, x := range st.Header.Sessions {
			if noteErr := c.note(liveSessionSQL, x.ID); noteErr != nil {
				return noteErr
			}
		}
		return nil
	})
	return agents + sessions, err
}

// survivors counts the rows of the file that the store holds too.
type survivors struct {
	ctx context.Context
	tx  *sql.Tx
	n   int64
}

// note counts the file's row as a survivor when the lookup (a constant of
// import_staged_sql.go) finds it in the store.
func (c *survivors) note(query string, args ...any) error {
	missing, err := absent(c.ctx, c.tx, query, args...)
	if err != nil {
		return err
	}
	if !missing {
		c.n++
	}
	return nil
}

// unionCount returns the number of rows of the store (the count statement) and
// of the file (fileRows) together, a row in both counted once: walk calls
// c.note for each row of the file.
func unionCount(ctx context.Context, tx *sql.Tx, liveCountSQL string, fileRows int, walk func(c *survivors) error) (int64, error) {
	live, err := stagedCount(ctx, tx, liveCountSQL)
	if err != nil {
		return 0, err
	}
	c := &survivors{ctx: ctx, tx: tx}
	if err := walk(c); err != nil {
		return 0, err
	}
	return live + int64(fileRows) - c.n, nil
}

// stagedCount runs a row-count statement (a constant of import_staged_sql.go).
func stagedCount(ctx context.Context, tx *sql.Tx, query string) (int64, error) {
	var n int64
	if err := tx.QueryRowContext(ctx, query).Scan(&n); err != nil {
		return 0, fmt.Errorf("count the store's rows: %w", err)
	}
	return n, nil
}

// countMergedNodes counts the staged nodes a merge writes: the ones the store
// lacks and the ones mergeWouldWrite says it writes.
func (s *Store) countMergedNodes(ctx context.Context, tx *sql.Tx, st *StagedExport) (int64, error) {
	var changed int64
	carries := carriesNodeColumns(st.Header.SchemaVersion)
	err := st.eachStagedNode(ctx, st.db, func(_ int, n *exportNode) error {
		writes, err := mergeWouldWrite(ctx, tx, n, carries)
		if writes {
			changed++
		}
		return err
	})
	return changed, err
}

// mergeWouldWrite reports whether mergeImportNode writes the file's node n
// (FR-7.8), deciding as it does and writing nothing: a node new to the store is
// inserted; one whose content hash differs is updated; one whose hash is equal
// is written only when the merged annotations or activity grew, the file's
// uid is adopted, or the node's workflow values differ (a resolution then
// records its choice in the activity). Any other column that differs under an
// equal hash is not written (mergeUnchangedContent). It returns the errors
// mergeImportNode returns for the node (a different task under the id).
func mergeWouldWrite(ctx context.Context, tx *sql.Tx, n *exportNode, fileCarriesAllColumns bool) (bool, error) {
	var hash sql.NullString
	err := tx.QueryRowContext(ctx, liveNodeHashSQL, n.ID).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("check node %s: %w", n.ID, err)
	}
	local, err := scanExportNode(tx.QueryRowContext(ctx, liveNodeByIDSQL, n.ID))
	if err != nil {
		return false, fmt.Errorf("read local node %s: %w", n.ID, err)
	}
	if err := refuseDifferentTask(&local, n); err != nil {
		return false, err
	}
	merged := *n // as mergeImportNode: merge into a copy
	if !fileCarriesAllColumns {
		keepLocalNodeColumns(&merged, &local)
	}
	if !copyIsCurrent(&local, n, fileCarriesAllColumns) {
		if err := keepLocalBlankedFields(&merged, &local); err != nil {
			return false, fmt.Errorf("merge node %s: %w", n.ID, err)
		}
	}
	streamsChanged := mergeNodeStreams(&merged, &local)
	if !hash.Valid || hash.String != n.ContentHash {
		return true, nil
	}
	adoptsUID := merged.UID != "" && merged.UID != local.UID
	return streamsChanged || adoptsUID || len(workflowDiffs(&local, n)) > 0, nil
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

// countHistoryAndInbox counts the history entries (on nodes, and top-level) the
// union would store, and the inbox events the store lacks: both modes union
// them in (countHistoryEntries).
func (s *Store) countHistoryAndInbox(ctx context.Context, tx *sql.Tx, st *StagedExport) (int64, error) {
	history, err := s.countHistoryEntries(ctx, tx, st)
	if err != nil {
		return 0, err
	}
	inbox, err := countInboxEvents(ctx, tx, st)
	return history + inbox, err
}

// countInboxEvents counts the inbox events of the journal the store lacks, and
// the acknowledged ones whose agent_inbox_ack row the store lacks: importInboxEvent
// writes that row for every acknowledged event, one the store holds included. An
// event is one change, counted once, whether or not its acknowledgment is new.
func countInboxEvents(ctx context.Context, tx *sql.Tx, st *StagedExport) (int64, error) {
	if st.Header.InboxJournal == nil {
		return 0, nil
	}
	var added int64
	for _, e := range st.Header.InboxJournal.Events {
		changes, err := inboxEventWrites(ctx, tx, e)
		if err != nil {
			return 0, err
		}
		if changes {
			added++
		}
	}
	return added, nil
}

// inboxEventWrites reports whether importInboxEvent writes a row for e: the
// event itself when the store lacks it, else its acknowledgment when e is acked
// and the store lacks the ack row.
func inboxEventWrites(ctx context.Context, tx *sql.Tx, e inboxJournalEvent) (bool, error) {
	missing, err := absent(ctx, tx, liveInboxEventSQL, e.EventID)
	if err != nil || missing || !e.Acked {
		return missing, err
	}
	var payload model.CommentPayload
	if err = json.Unmarshal([]byte(e.Payload), &payload); err != nil {
		return false, fmt.Errorf("decode restored inbox recipient: %w", err)
	}
	return absent(ctx, tx, liveInboxAckSQL, payload.To, e.EventID)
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
