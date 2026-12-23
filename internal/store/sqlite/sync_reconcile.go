// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
)

// MTIX-15.6.2 reconciliation execution per FR-18.13 / SYNC-DESIGN section
// 10. Three executable paths the user can choose when local history
// diverges from the hub. Each runs in a single SQLite tx so a failure
// rolls back the entire change.

// IDRenameMapFilename is the path under .mtix/ where the id-rename-map
// JSON is written so post-reconciliation agent sessions can look up
// "where did MTIX-3 go" after a RenameTo.
const IDRenameMapFilename = "id-rename-map.json"

// ReconcileAuditFilename is the path under .mtix/ where the audit log
// is appended (one JSON line per RECONCILE_START / RENAME_NODE /
// RECONCILE_DONE event).
const ReconcileAuditFilename = "reconcile.audit.log"

// IDRenameMap is the on-disk shape of the rename map.
type IDRenameMap struct {
	RenamedAt string            `json:"renamed_at"`
	Path      string            `json:"path"` // "discard-local" | "rename-to" | "import-as"
	Partial   bool              `json:"partial"`
	Map       map[string]string `json:"map"`
}

// auditEvent is the shape of a single line in reconcile.audit.log.
type auditEvent struct {
	Type      string         `json:"type"` // RECONCILE_START | RENAME_NODE | RECONCILE_DONE
	Timestamp string         `json:"timestamp"`
	Path      string         `json:"path,omitempty"`
	NewPrefix string         `json:"new_prefix,omitempty"`
	ParentID  string         `json:"parent_id,omitempty"`
	NodeCount int            `json:"node_count,omitempty"`
	OldID     string         `json:"old_id,omitempty"`
	NewID     string         `json:"new_id,omitempty"`
	Duration  int64          `json:"duration_ms,omitempty"`
	Extra     map[string]any `json:"extra,omitempty"`
}

// DiscardLocal drops the local mutable state (nodes, dependencies, sync
// events, conflicts, applied events, staged ids, quarantine), rewinds every
// cursor that indexes into the journal (inbox, hook dispatch, wake, relay
// publish), and resets the meta.sync.* sentinels.
// The DB schema and meta keys remain — only the data is cleared. Use
// when the user wants to take the hub's state as the new ground truth.
//
// Atomicity: single tx wrapping every DELETE; rollback on error
// leaves the local store unchanged.
func DiscardLocal(ctx context.Context, s *Store, mtixDir string) (err error) {
	if guardErr := refuseDiscardRestoredInbox(ctx, s.readDB); guardErr != nil {
		return guardErr
	}
	startedAt := s.clock().UTC()
	startEvent := auditEvent{
		Type:      "RECONCILE_START",
		Timestamp: startedAt.Format(time.RFC3339Nano),
		Path:      "discard-local",
	}
	if appendErr := appendAuditEvent(mtixDir, startEvent); appendErr != nil {
		return fmt.Errorf("DiscardLocal: audit start: %w", appendErr)
	}
	defer func() {
		writeIDRenameMap(mtixDir, "discard-local", nil, err != nil)
	}()

	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		if guardErr := refuseDiscardRestoredInbox(ctx, tx); guardErr != nil {
			return guardErr
		}
		if clearErr := clearDiscardedJournal(ctx, tx); clearErr != nil {
			return clearErr
		}

		// FR-20, MTIX-112.2.2.1: reset wake progress in the journal wipe transaction.
		if wakeErr := trimWakeToJournal(ctx, tx); wakeErr != nil {
			return wakeErr
		}
		return s.rebuildDecisions(ctx, tx)
	})
	if err != nil {
		return err
	}

	doneEvent := auditEvent{
		Type:      "RECONCILE_DONE",
		Timestamp: s.clock().UTC().Format(time.RFC3339Nano),
		Path:      "discard-local",
		Duration:  time.Since(startedAt).Milliseconds(),
	}
	if appendErr := appendAuditEvent(mtixDir, doneEvent); appendErr != nil {
		return fmt.Errorf("DiscardLocal: audit done: %w", appendErr)
	}
	return nil
}

// RenameTo rewrites every local node ID from <oldprefix>-... to
// <newprefix>-... atomically. Updates the nodes table, dependencies
// (both from_id and to_id), sync_events.node_id, and sync_projects.
// Returns the number of nodes renamed.
//
// Refuses with model.ErrInvalidInput if newPrefix is empty or matches
// the existing prefix.
//
// Atomicity: a single tx wraps every UPDATE so a failure mid-rename
// rolls the whole thing back. The id-rename-map.json file is written
// AFTER the tx commits (with partial=false) or NOT written if the tx
// errors (partial=true marker file written instead).
func RenameTo(ctx context.Context, s *Store, mtixDir, newPrefix string) (renamedCount int, err error) {
	if !isValidProjectPrefix(newPrefix) {
		return 0, fmt.Errorf("RenameTo: invalid newPrefix %q: %w", newPrefix, model.ErrInvalidInput)
	}

	mapping, err := buildRenameMapping(ctx, s, newPrefix)
	if err != nil {
		return 0, err
	}
	if len(mapping) == 0 {
		return 0, nil
	}

	startedAt := s.clock().UTC()
	if appendErr := appendAuditEvent(mtixDir, auditEvent{
		Type: "RECONCILE_START", Timestamp: startedAt.Format(time.RFC3339Nano),
		Path: "rename-to", NewPrefix: newPrefix, NodeCount: len(mapping),
	}); appendErr != nil {
		return 0, fmt.Errorf("RenameTo: audit start: %w", appendErr)
	}

	defer func() {
		writeIDRenameMap(mtixDir, "rename-to", mapping, err != nil)
	}()

	// MTIX-95.31.19.3: every renamed task records its new display path and parent, as a renumber does.
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		count, txErr := s.recordRename(ctx, tx, mapping, model.HistoryOriginLocal, func() (int, error) {
			return executeRenameTx(ctx, s, tx, mtixDir, mapping, newPrefix)
		})
		renamedCount = count
		return txErr
	})
	if err != nil {
		return 0, err
	}

	if appendErr := appendAuditEvent(mtixDir, auditEvent{
		Type: "RECONCILE_DONE", Timestamp: s.clock().UTC().Format(time.RFC3339Nano),
		Path: "rename-to", NewPrefix: newPrefix, NodeCount: renamedCount,
		Duration: time.Since(startedAt).Milliseconds(),
	}); appendErr != nil {
		return renamedCount, fmt.Errorf("RenameTo: audit done: %w", appendErr)
	}
	return renamedCount, nil
}

// ImportAs re-parents the entire local tree under parentID. Every
// root node becomes a child of parentID with a new ID derived from
// parentID's namespace; descendants follow their root's renumbering.
//
// Example: local has MTIX-1, MTIX-2 (both roots). ImportAs("PROJ-7")
// renames MTIX-1 -> PROJ-7.1, MTIX-2 -> PROJ-7.2. A pre-existing
// MTIX-1.5 becomes PROJ-7.1.5.
//
// Atomicity: single tx wrapping every UPDATE.
//
// PRECONDITION: parentID MUST already exist as a node in the local
// store. The CLI workflow (mtix sync reconcile --import-as PROJ-7)
// ensures this by running mtix sync clone first to fetch the parent
// from the hub. ImportAs returns model.ErrNotFound if the parent is
// missing locally so the caller can surface a clear error.
func ImportAs(ctx context.Context, s *Store, mtixDir, parentID string) (renamedCount int, err error) {
	if parentID == "" {
		return 0, fmt.Errorf("ImportAs: parentID required: %w", model.ErrInvalidInput)
	}
	// Verify the parent exists locally — the FK on nodes.parent_id
	// requires it. If the caller skipped mtix sync clone, this is the
	// first detectable error; refuse early so no audit/log/map
	// artifacts are written.
	var exists int
	err = s.readDB.QueryRowContext(ctx,
		`SELECT 1 FROM nodes WHERE id = ?`, parentID,
	).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("ImportAs: parent %s not in local store (run mtix sync clone first): %w",
			parentID, model.ErrNotFound)
	}
	if err != nil {
		return 0, fmt.Errorf("ImportAs: probe parent %s: %w", parentID, err)
	}

	mapping, err := buildImportAsMapping(ctx, s, parentID)
	if err != nil {
		return 0, err
	}
	if len(mapping) == 0 {
		return 0, nil
	}

	startedAt := s.clock().UTC()
	if appendErr := appendAuditEvent(mtixDir, auditEvent{
		Type: "RECONCILE_START", Timestamp: startedAt.Format(time.RFC3339Nano),
		Path: "import-as", ParentID: parentID, NodeCount: len(mapping),
	}); appendErr != nil {
		return 0, fmt.Errorf("ImportAs: audit start: %w", appendErr)
	}

	defer func() {
		writeIDRenameMap(mtixDir, "import-as", mapping, err != nil)
	}()

	// MTIX-95.31.19.3: every renamed task records its new display path and parent, as a renumber does.
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		count, txErr := s.recordRename(ctx, tx, mapping, model.HistoryOriginImport, func() (int, error) {
			return executeImportAsTx(ctx, s, tx, mtixDir, mapping, parentID)
		})
		renamedCount = count
		return txErr
	})
	if err != nil {
		return 0, err
	}

	if appendErr := appendAuditEvent(mtixDir, auditEvent{
		Type: "RECONCILE_DONE", Timestamp: s.clock().UTC().Format(time.RFC3339Nano),
		Path: "import-as", ParentID: parentID, NodeCount: renamedCount,
		Duration: time.Since(startedAt).Milliseconds(),
	}); appendErr != nil {
		return renamedCount, fmt.Errorf("ImportAs: audit done: %w", appendErr)
	}
	return renamedCount, nil
}

// executeImportAsTx is the body of ImportAs's tx. Same shape as
// executeRenameTx but with the formerly-root parent_id assignment
// step folded in.
func executeImportAsTx(
	ctx context.Context, s *Store, tx *sql.Tx,
	mtixDir string, mapping map[string]string, parentID string,
) (int, error) {
	if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
		return 0, fmt.Errorf("defer FK: %w", err)
	}
	count, err := applyRenameLoop(ctx, s, tx, mtixDir, mapping)
	if err != nil {
		return count, err
	}
	if err := assignParentToFormerRoots(ctx, tx, mapping, parentID); err != nil {
		return count, err
	}
	if err := realignMovedColumns(ctx, tx, mapping); err != nil { // MTIX-107.58
		return count, err
	}
	newRootPrefix, _ := splitProjectPrefix(parentID)
	if err := updateSentinelsAfterReconcile(ctx, tx, newRootPrefix); err != nil {
		return count, err
	}
	return count, advanceImportedCounters(ctx, tx, parentID) // MTIX-95.38
}

// assignParentToFormerRoots sets parent_id = parentID for every
// node that was a root before ImportAs (its old ID had no dot).
func assignParentToFormerRoots(ctx context.Context, tx *sql.Tx, mapping map[string]string, parentID string) error {
	for oldID, newID := range mapping {
		if strings.Contains(oldID, ".") {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE nodes SET parent_id = ? WHERE id = ?`, parentID, newID,
		); err != nil {
			return fmt.Errorf("set parent_id for %s: %w", newID, err)
		}
	}
	return nil
}
