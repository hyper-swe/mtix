// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// The kinds of AutoImportRefusal (MTIX-95.31.2).
const (
	refusalLossy           = "lossy"
	refusalConflict        = "conflict"
	refusalNewerSchema     = "newer_schema"
	refusalInvalidFile     = "invalid_file"
	refusalUnreadableStore = "unreadable_store"
	refusalBackupFailed    = "backup_failed"
	refusalNotImported     = "not_imported"
)

// resolutionFor names the way out of a pending refusal, by its kind.
// A newer schema needs an upgrade: mtix sync --fix would rewrite the board
// in this build's older format. When the refusal records what a replace
// of the file would delete, the replace option names it (MTIX-95.31.4).
// A conflict's line says what the merge keeps and names the way out when
// nothing changed locally, and a not_imported line says what the merge
// keeps (MTIX-95.31.11).
func resolutionFor(refusal *AutoImportRefusal) string {
	replace := "mtix import .mtix/tasks.json --mode replace"
	if refusal.Loss != "" {
		replace += ", which deletes " + refusal.Loss
	}
	replace += " (" + replaceNeedsTypedCount + ")"
	keepFile := "keep the file with " + replace
	if refusal.Synced {
		// A replace import is refused on a store that syncs (MTIX-107.31).
		replace, keepFile = syncedReplaceWays, syncedReplaceWays
	}
	mergeWay := "merge them with mtix import .mtix/tasks.json --mode merge (" + mergeKeeps + ")"
	if refusal.Synced {
		mergeWay = syncedMergeWays // a merge import is refused on a project that syncs (MTIX-112.17.16.16)
	}
	if refusal.RestoredInbox {
		replace, keepFile = sqlite.RestoredInboxRecovery, sqlite.RestoredInboxRecovery
	}
	switch refusal.Kind {
	case refusalNewerSchema:
		return "It was written by a newer mtix: upgrade mtix, then run any mtix command. " +
			"Rewriting it from the local store would downgrade it to this older format"
	case refusalConflict:
		return "Both it and the local store changed since the last sync: " + mergeWay + ", keep the local store with " +
			"mtix sync --fix, or " + keepFile + "; " + unchangedRecovery
	case refusalMergeSynced:
		return "It changes tasks this store holds, and an import writes no sync journal on a project that syncs: " +
			syncedUpdatesWays
	case refusalInvalidFile:
		return "It fails its checks (mtix sync shows why): if it was edited or merged by hand, repair and check it, " +
			"then run mtix import .mtix/tasks.json --recompute-checksum; to keep the local board, run mtix sync --fix"
	case refusalUnreadableStore:
		return "The local store cannot be read: run mtix recover (see its report), then import the file"
	case refusalBackupFailed:
		return "The backup before the import could not be written: free disk space; the next command retries"
	case refusalNotImported:
		return "Import it with mtix import .mtix/tasks.json --mode merge (" + mergeKeeps + "), " +
			"or keep the local board with mtix sync --fix; on a project that syncs with a hub the merge is refused, " +
			"so keep the local board with mtix sync --fix (after mtix sync pull to take the hub's board as well)"
	}
	if refusal.Synced {
		return "Resolve it: " + mergeWay + ", keep the local store with mtix sync --fix, or " + replace
	}
	return "Resolve it with mtix import .mtix/tasks.json --mode merge, mtix sync --fix or " + replace
}

// keepPulledBoard reports whether auto-export must leave .mtix/tasks.json
// as it is (MTIX-95.31.2): an auto-import of it is pending, or it changed on
// disk since mtix last wrote or imported it and the automatic import run
// now does not import it. Then the refusal is recorded as pending and one
// line says so. This protects a pulled board from every writer, the CLI and
// the long-running ones (MCP server, mtix serve, daemon) alike, which
// auto-import only when they start.
func (s *SyncService) keepPulledBoard(ctx context.Context, mtixDir string) (bool, error) {
	if s.exportBlockedByPendingImport(mtixDir) {
		return true, nil
	}
	diskHash, changed, err := s.boardChangedOnDisk(ctx, mtixDir)
	if err != nil {
		return true, err
	}
	if !changed {
		return false, nil
	}
	importErr := s.autoImport(ctx, mtixDir)
	_, stillChanged, err := s.boardChangedOnDisk(ctx, mtixDir)
	if err != nil {
		return true, err
	}
	if !stillChanged {
		return false, nil // imported: the export writes the store, the board included
	}
	if refusal := s.readRefusal(mtixDir); refusal == nil || refusal.FileHash != diskHash || refusal.ResolvedAt != "" {
		reason := "tasks.json changed on disk and was not imported"
		switch {
		case importErr != nil:
			reason += ": " + importErr.Error()
		case !s.AutoImportEnabled():
			reason += ": automatic import is off (sync.auto_sync is false)"
		}
		s.recordRefusal(mtixDir, diskHash, refusalNotImported, reason)
	}
	return s.exportBlockedByPendingImport(mtixDir), nil
}

// boardChangedOnDisk returns the hash of .mtix/tasks.json and whether it
// changed since mtix last wrote or imported it: its hash is not the stored
// one (sync.sha256, written by every export and import). A file this
// database exported but whose stored hash is stale (a sibling process
// between its write and its hash update) counts as changed; the automatic
// import run next recognizes it (isOwnExport) and records its hash. A
// missing file has nothing to protect. A non-ENOENT read error stops automatic
// export: an existing board cannot be replaced before it has been read.
//
// MTIX-130.20.2: when the last publication's record proves tasks.json is the
// file that publication wrote (publishedBoardIntact: size, modification time,
// change time, inode, device and sync.sha256 all equal the record), the
// record's hash is the answer and the 27 MB file is neither read nor hashed.
// Where the record cannot prove identity (no change time or file id, or a
// whole-second time) the file is read and hashed once and its hash must equal
// the recorded one. Any mismatch or error reads and hashes as before.
func (s *SyncService) boardChangedOnDisk(ctx context.Context, mtixDir string) (string, bool, error) {
	if recorded := s.publishedBoardHash(ctx, mtixDir); recorded != "" {
		return recorded, false, nil
	}
	// #nosec G703 -- caller selects the local project directory; tasks.json is the fixed board filename, not a path taken from its content.
	data, err := s.publishedReader()(filepath.Join(mtixDir, "tasks.json"))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read board before automatic export: %w", err)
	}
	diskHash := fmt.Sprintf("%x", sha256.Sum256(data))
	// #nosec G703 -- caller selects the local project directory; data/sync.sha256 is fixed local bookkeeping, not a received path.
	stored, err := os.ReadFile(filepath.Join(mtixDir, "data", "sync.sha256"))
	return diskHash, err != nil || string(stored) != diskHash, nil
}

// exportBlockedByPendingImport reports whether auto-export must leave
// .mtix/tasks.json alone because an auto-import of it is pending: the file
// on disk was refused and not resolved (MTIX-95.31.2). Rewriting it from
// the local store would silently drop every change it carries. The first
// time per pending file it prints one line saying so and how to resolve
// that kind of refusal.
func (s *SyncService) exportBlockedByPendingImport(mtixDir string) bool {
	refusal := s.readRefusal(mtixDir)
	if refusal == nil || refusal.ResolvedAt != "" || refusal.FileHash == "" {
		return false
	}
	// #nosec G703 -- caller selects the local project directory; tasks.json is the fixed board filename, not a path taken from its content.
	fileBytes, err := s.publishedReader()(filepath.Join(mtixDir, "tasks.json"))
	if err != nil || !s.refusalPending(mtixDir, refusal, fileBytes) {
		return false
	}
	s.noticeOnce("export:"+refusal.FileHash, "mtix: .mtix/tasks.json was not rewritten because it changed on "+
		"disk and has not been imported (see mtix sync); your change is saved in the local store. "+
		resolutionFor(refusal)+"\n")
	s.logger.Debug("sync_export_skipped", "event", "sync_export_skipped", "pending_file_hash", refusal.FileHash)
	return true
}

// ForceExport rewrites .mtix/tasks.json from the local store, even while
// an auto-import of it is pending or it changed on disk, without importing
// it, and marks a pending refusal resolved (mtix sync --fix, MTIX-95.31.2).
// The changes the file on disk carried are dropped, except that a tasks.json
// that differs from the last export is first kept in data/refused-boards
// (MTIX-112.17.16.16). It returns nil only when tasks.json was written: a
// sync lock another process holds for the whole bounded wait (2 s) returns
// ErrExportLockBusy (a model.ErrConflict) with a pending export request
// recorded and tasks.json untouched (MTIX-342).
func (s *SyncService) ForceExport(ctx context.Context, mtixDir string) error {
	written, err := s.exportBoardPassWith(ctx, mtixDir, false, waitForExportLock)
	if err != nil {
		return err
	}
	if !written {
		return ErrExportLockBusy // never report a skipped rewrite as done
	}
	return nil
}

// ResolveRefusalByImport is called after an explicit mtix import of
// importedPath (MTIX-95.31.2). When that file is the .mtix/tasks.json on
// disk, it records the file as imported (sync.sha256) and resolves a
// refusal of it, so the export after the import rewrites the board instead
// of treating it as a changed, unimported file. An import of any other
// file changes nothing here.
func (s *SyncService) ResolveRefusalByImport(mtixDir, importedPath string) error {
	imported, err := os.ReadFile(importedPath) //nolint:gosec // an operator-supplied import path, already read by the import
	if err != nil {
		return fmt.Errorf("read the imported file: %w", err)
	}
	onDisk, err := os.ReadFile(filepath.Join(mtixDir, "tasks.json"))
	if err != nil {
		return nil // no board on disk to reconcile
	}
	if !bytes.Equal(imported, onDisk) {
		return nil
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(onDisk))
	if err := s.writeHashFile(filepath.Join(mtixDir, "data", "sync.sha256"), hash); err != nil {
		return err
	}
	return s.resolveRefusal(mtixDir, hash)
}

// resolveRefusal marks the recorded refusal resolved, when there is one
// that is unresolved and, if fileHash is not empty, is for that file.
func (s *SyncService) resolveRefusal(mtixDir, fileHash string) error {
	refusal := s.readRefusal(mtixDir)
	if refusal == nil || refusal.ResolvedAt != "" || refusal.FileHash == "" {
		return nil
	}
	if fileHash != "" && refusal.FileHash != fileHash {
		return nil
	}
	refusal.ResolvedAt = s.clock().UTC().Format(time.RFC3339)
	return s.writeRefusal(mtixDir, refusal)
}

// keepPulledBoardUnderLock rechecks protection after taking the export lock.
// It cannot import here: import would acquire the same lock recursively.
func (s *SyncService) keepPulledBoardUnderLock(ctx context.Context, mtixDir string) (bool, error) {
	if s.exportBlockedByPendingImport(mtixDir) {
		return true, nil
	}
	hash, changed, err := s.boardChangedOnDisk(ctx, mtixDir)
	if err != nil {
		return true, err
	}
	if !changed {
		return false, nil
	}
	s.recordRefusal(mtixDir, hash, refusalNotImported,
		"tasks.json changed while acquiring the export lock and was not imported")
	return true, nil
}
