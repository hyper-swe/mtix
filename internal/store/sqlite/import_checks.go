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

// errDryRun rolls back the transaction of a dry-run import
// (countImportChanges).
var errDryRun = errors.New("dry run: roll back")

// ErrStoreChangedSinceCheck is returned by Store.Import, which then writes
// nothing, when the caller passed IfStoreUnchanged and the store changed
// after the caller checked it (MTIX-95.31.4): the automatic import compares
// the file with the store and must not replace a store that has changed
// since. Running the check again decides anew.
var ErrStoreChangedSinceCheck = errors.New("the local store changed after the import was checked")

// ImportOption adjusts what Store.Import does inside its transaction
// (MTIX-95.31.4).
type ImportOption func(*importConfig)

// importConfig collects the ImportOptions of one import.
type importConfig struct {
	// checkStore and storeChecksum: IfStoreUnchanged was passed with
	// storeChecksum.
	checkStore    bool
	storeChecksum string
	// localMoves are the local writes before a merge: backfill uids and
	// renumbers (renumberLocalFirst).
	localMoves localWrites
	// workflow settles the tasks whose workflow values differ (MTIX-95.31.13).
	workflow WorkflowResolution
	// asSynced makes the replace guards treat the store as synced although it
	// holds no mark or cursor yet (AsSyncedStore, MTIX-107.31.8).
	asSynced bool
}

// AsSyncedStore makes a replace import treat the store as one that syncs
// with a hub or relay, whatever the store itself records: the replace is
// refused when it would drop a task whose events the sync log holds, and
// the pending events of dropped tasks are not discarded (MTIX-107.31.8).
// The caller passes it for evidence that is only transient, such as an
// exported hub DSN, which must refuse a replace while it is set but must not
// write the sticky hub-connected mark.
func AsSyncedStore() ImportOption {
	return func(c *importConfig) { c.asSynced = true }
}

// IfStoreUnchanged makes the import write nothing, and return
// ErrStoreChangedSinceCheck, unless the store's nodes and dependencies
// still have the export checksum checksum: the Checksum of the store's
// Export the caller checked (MTIX-95.31.4). The check runs inside the
// import's transaction, which holds the write lock from its start (BEGIN
// IMMEDIATE), so no write can land between the check and the import.
func IfStoreUnchanged(checksum string) ImportOption {
	return func(c *importConfig) {
		c.checkStore, c.storeChecksum = true, checksum
	}
}

// renumberLocalFirst makes the import move the planned local tasks, inside
// its transaction and before it writes the file's nodes (MTIX-95.31.4,
// planLocalRenumbers).
func renumberLocalFirst(moves localWrites) ImportOption {
	return func(c *importConfig) { c.localMoves = moves }
}

// collectImportOptions applies opts, skipping nil ones.
func collectImportOptions(opts []ImportOption) importConfig {
	var cfg importConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

// verifyStoreUnchanged returns ErrStoreChangedSinceCheck when cfg asks for
// the check (IfStoreUnchanged) and the store's nodes and dependencies, read
// through the import's transaction tx, no longer have the checksum the
// caller checked (MTIX-95.31.4). It computes the checksum exactly as
// Export does.
func (s *Store) verifyStoreUnchanged(ctx context.Context, tx *sql.Tx, cfg importConfig) error {
	if !cfg.checkStore {
		return nil
	}
	current, err := s.storeChecksumTx(ctx, tx)
	if err != nil {
		return fmt.Errorf("re-check the store before the import: %w", err)
	}
	if current != cfg.storeChecksum {
		return fmt.Errorf("nothing was imported: %w", ErrStoreChangedSinceCheck)
	}
	return nil
}

// refuseEmptyImport rejects importing zero nodes into a non-empty database
// unless forced (FR-7.8). Its staged equivalent is ValidateStaged
// (import_staged_validate.go), which refuses a file of zero staged nodes with
// the same text through refuseEmptyCount; TestStagedRefuseEmpty_MatchesRefuseEmptyImport
// pins the two against each other.
func (s *Store) refuseEmptyImport(ctx context.Context, data *ExportData, force bool) error {
	return s.refuseEmptyCount(ctx, len(data.Nodes), force)
}

// refuseEmptyCount is refuseEmptyImport for a file of nodes nodes, however it
// is held (decoded, or staged: ValidateStaged).
func (s *Store) refuseEmptyCount(ctx context.Context, nodes int, force bool) error {
	if nodes > 0 || force {
		return nil
	}
	var existingCount int
	if countErr := s.readDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM nodes").Scan(&existingCount); countErr == nil && existingCount > 0 {
		return fmt.Errorf(
			"import contains zero nodes but database has %d \u2014 use --force to confirm: %w",
			existingCount, model.ErrInvalidInput)
	}
	return nil
}

// countImportChanges runs the import in a transaction it rolls back, and
// returns how many rows it would insert, update or delete (SQLite's
// total_changes over the transaction; MTIX-95.31.4), and the store's export
// checksum read at the start of that transaction: the real import passes it
// to IfStoreUnchanged, so a write committed between the two makes the
// import write nothing. It works on a copy of the file's node list, because
// writing a node normalizes its node_type, and the real import must still
// verify the file's checksum.
//
// Staged equivalents (import_staged_*.go; MTIX-2.3.2.3.1): the checksum is read
// by storeChecksumTx (import_staged_live.go), which equals Export's checksum on
// every store (TestStoreChecksum_MatchesExportChecksum), and the change count by
// Store.DryRunStaged (import_staged_count.go), which reads the staged rows
// instead of an ExportData and is zero exactly when this count is zero
// (TestDryRunStaged_ZeroExactlyWhenTheInMemoryCountIsZero and
// TestDryRunStaged_HistoryTheUnionSkipsCountsNothing). It is not the same
// number when non-zero: total_changes also counts the rows of the search index
// and of the progress roll-up, which only running the writes reveals.
func (s *Store) countImportChanges(ctx context.Context, data *ExportData, mode ImportMode,
	moves localWrites, workflow WorkflowResolution) (int64, string, error) {
	dry := *data
	dry.Nodes = append([]exportNode(nil), data.Nodes...)
	var changes int64
	var checksum string
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var sumErr error
		if checksum, sumErr = s.storeChecksumTx(ctx, tx); sumErr != nil {
			return fmt.Errorf("read the store before the import: %w", sumErr)
		}
		// Rows this connection has changed so far.
		before, err := readChangeCounters(ctx, tx)
		if err != nil {
			return err
		}
		if applyErr := s.applyDryImport(ctx, tx, &dry, mode, moves, workflow); applyErr != nil {
			return applyErr
		}
		// Rows changed by the import.
		after, err := readChangeCounters(ctx, tx)
		if err != nil {
			return err
		}
		changes = after.rows - before.rows - (after.gen - before.gen)
		return errDryRun
	})
	if !errors.Is(err, errDryRun) {
		return 0, "", err
	}
	return changes, checksum, nil
}

// applyDryImport applies the import inside the caller's transaction, which the
// caller rolls back after counting what it changed.
func (s *Store) applyDryImport(ctx context.Context, tx *sql.Tx, dry *ExportData, mode ImportMode,
	moves localWrites, workflow WorkflowResolution) error {
	if err := checkInboxJournalCollisions(ctx, tx, dry.InboxJournal); err != nil {
		return err
	}
	if err := applyLocalRenumbers(ctx, tx, moves); err != nil {
		return err
	}
	var applyErr error
	if mode == ImportModeReplace {
		_, applyErr = replaceAllData(ctx, tx, dry, false)
	} else {
		_, applyErr = mergeAllData(ctx, tx, dry, workflowPolicy{workflow, s.clock(), s.progressWeightedOn()})
	}
	if applyErr != nil {
		return applyErr
	}
	return importInboxJournal(ctx, tx, dry.InboxJournal)
}

// Check the writer-locked state before renumbering can alter event evidence.
func (s *Store) checkImportState(ctx context.Context, tx *sql.Tx, data *ExportData, cfg importConfig) error {
	if err := s.verifyStoreUnchanged(ctx, tx, cfg); err != nil {
		return err
	}
	if err := refuseInvalidImportIDs(ctx, tx, data); err != nil {
		return err
	}
	return checkInboxJournalCollisions(ctx, tx, data.InboxJournal)
}

// changeCounters is a reading of the connection's changed-row total and of the
// export change counter.
type changeCounters struct{ rows, gen int64 }

// readChangeCounters reads total_changes() and the export change counter. Each
// change trigger firing adds one counted row of its own (MTIX-130.20.2), so the
// counter's movement is subtracted from the import's changed rows.
func readChangeCounters(ctx context.Context, tx *sql.Tx) (changeCounters, error) {
	var c changeCounters
	if err := tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&c.rows); err != nil {
		return changeCounters{}, fmt.Errorf("count the import's changes: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT gen FROM export_generation WHERE id = 1`).Scan(&c.gen); err != nil {
		return changeCounters{}, fmt.Errorf("read the export change counter: %w", err)
	}
	return c, nil
}
