// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// AutoExport publishes changed DB content to .mtix/tasks.json per FR-15.3,
// retaining the existing bytes and timestamp when content is unchanged,
// (exportBoardPassWith), unless that would overwrite a board that changed on disk
// and was not imported (MTIX-95.31.2, keepPulledBoard): it then runs the
// automatic import first, and when that does not import the board, keeps
// it, records the refusal as pending and says so in one line.
func (s *SyncService) AutoExport(ctx context.Context, mtixDir string) error {
	markErr := s.RequestExport(mtixDir)
	// A recorded request already backs the contended warning, so a busy lock
	// needs no second request write; a failed one leaves the pass to write it.
	mode := exportRequestRecorded
	if markErr != nil {
		mode = recordExportRequest
	}
	return errors.Join(markErr, s.runAutoExportMode(ctx, mtixDir, automaticExportPasses, mode))
}

const automaticExportPasses = 3

// runAutoExport bounds catch-up work and releases each lock before the next
// pass. Contention, refusal, metadata errors and publication errors stop it.
func (s *SyncService) runAutoExport(ctx context.Context, mtixDir string, passes int) error {
	return s.runAutoExportMode(ctx, mtixDir, passes, recordExportRequest)
}

// runAutoExportMode is runAutoExport with the busy-lock handling of each
// pass: a later pass runs only while requests are pending, so a request
// recorded before the first pass still backs its warning.
func (s *SyncService) runAutoExportMode(ctx context.Context, mtixDir string, passes int, mode contendedMode) error {
	for pass := 0; pass < passes; pass++ {
		completed, err := s.exportBoardPassWith(ctx, mtixDir, true, mode)
		if err != nil || !completed {
			return err
		}
		status, err := s.PendingExports(ctx, mtixDir)
		if err != nil || status.Count == 0 {
			return err
		}
	}
	return nil
}

// exportBoard writes the current DB state to .mtix/tasks.json per FR-15.3,
// without the MTIX-95.31.2 check AutoExport makes first: deterministic
// export, atomic temp+rename write, then the file hash and the DB hash for
// conflict detection. It is the explicit rewrite, so it reports a skipped
// export (ErrExportLockBusy) instead of nil (MTIX-342).
func (s *SyncService) exportBoard(ctx context.Context, mtixDir string) error {
	return s.ForceExport(ctx, mtixDir)
}

func (s *SyncService) exportBoardProtected(ctx context.Context, mtixDir string, protect bool) error {
	_, err := s.exportBoardPass(ctx, mtixDir, protect)
	return err
}

// contendedExportWarning is logged when the sync lock is busy; a durable
// pending export request has been recorded before it is logged. It points
// only at the read-only mtix sync status, never at mtix sync --fix, which
// discards a pulled board (MTIX-130.19).
const contendedExportWarning = "sync lock busy: auto-export deferred; pending export request recorded and will be retried; run 'mtix sync status' to check it"

// contendedMode is the way an export pass treats a busy lock (MTIX-130.19).
type contendedMode int

const (
	// recordExportRequest records a pending request, then logs the automatic warning.
	recordExportRequest contendedMode = iota
	// exportRequestRecorded logs the automatic warning: the caller already recorded a request.
	exportRequestRecorded
	// waitForExportLock is an explicit rewrite (ForceExport): it waits a bounded time
	// for a busy lock, records a pending request and returns ErrExportLockBusy when
	// the lock stays busy, so the skip is never reported as a success (MTIX-342).
	waitForExportLock
)

func (s *SyncService) exportBoardPass(ctx context.Context, mtixDir string, protect bool) (bool, error) {
	return s.exportBoardPassWith(ctx, mtixDir, protect, recordExportRequest)
}

// exportBoardPassWith writes the current DB state to .mtix/tasks.json per
// FR-15.3 (deterministic export, atomic temp+rename write, then the file
// hash and the DB hash for conflict detection). A busy sync lock writes
// nothing and returns false; mode decides whether a pending export request
// is recorded first and which warning is logged (MTIX-130.19).
func (s *SyncService) exportBoardPassWith(ctx context.Context, mtixDir string, protect bool, mode contendedMode) (bool, error) {
	// A concurrent guard must see the published board and its matching hash,
	// so the pulled-board preflight runs inside the pass gate too.
	if err := s.acquirePass(ctx, mtixDir, protect); err != nil {
		return false, err
	}
	defer s.releasePass()
	if protect {
		if blocked, err := s.keepPulledBoard(ctx, mtixDir); blocked || err != nil {
			return false, err
		}
	} else {
		if _, err := s.keepRefusedBoard(mtixDir); err != nil {
			return false, err
		}
		if err := s.resolveRefusal(mtixDir, ""); err != nil {
			return false, err
		}
	}
	return s.exportWithFileLock(ctx, mtixDir, protect, mode)
}

// passGate returns the one-slot gate that serializes this service's export
// passes (MTIX-130.20.4).
func (s *SyncService) passGate() chan struct{} {
	s.exportGateOnce.Do(func() { s.exportGate = make(chan struct{}, 1) })
	return s.exportGate
}

// acquirePass takes the pass gate. A pass that has to queue first records
// durable intent when it is an explicit rewrite (automatic callers already
// recorded intent or are draining it), then waits for the holder or for ctx:
// on cancellation it returns the wrapped context error without starting a
// pass, and the pending request stays for a later retry (MTIX-130.20.4).
func (s *SyncService) acquirePass(ctx context.Context, mtixDir string, protect bool) error {
	gate := s.passGate()
	select {
	case gate <- struct{}{}:
		return nil
	default:
	}
	if !protect {
		if err := s.RequestExport(mtixDir); err != nil {
			return fmt.Errorf("record waiting explicit export: %w", err)
		}
	}
	if s.passQueued != nil {
		s.passQueued()
	}
	select {
	case gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for the running export pass: %w", ctx.Err())
	}
}

// releasePass frees the pass gate taken by acquirePass.
func (s *SyncService) releasePass() { <-s.passGate() }

func (s *SyncService) exportWithFileLock(ctx context.Context, mtixDir string, protect bool, mode contendedMode) (bool, error) {
	start := s.clock()
	lockFile, lockErr := s.acquireExportLock(ctx, mtixDir, mode)
	if lockErr != nil {
		// A skipped pass reports why: an explicit rewrite returns
		// ErrExportLockBusy (MTIX-342), an automatic pass logs the warning,
		// which promises a retry, so a durable request backs it.
		return false, s.skippedExportLock(mtixDir, mode, lockErr)
	}
	defer s.releaseLock(lockFile)
	if protect {
		if blocked, err := s.keepPulledBoardUnderLock(ctx, mtixDir); blocked || err != nil {
			return false, err
		}
	}
	cutoff, snapshotErr := s.snapshotPendingExport(ctx, mtixDir)
	if err := s.publishExport(ctx, mtixDir, start, protect); err != nil {
		return false, errors.Join(snapshotErr, err)
	}
	// An unreadable request snapshot cannot authorize deleting any requests.
	if snapshotErr != nil {
		return true, snapshotErr
	}
	return true, s.retireExportSnapshot(ctx, cutoff)
}

func (s *SyncService) retireExportSnapshot(ctx context.Context, cutoff int64) error {
	// Successful publication must finish its durability bookkeeping even when
	// a shutdown observer cancels the operation at the completed-publication log.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store.RetireExportRequest(cleanup, cutoff); err != nil {
		return fmt.Errorf("retire published export cutoff: %w", err)
	}
	return nil
}

func (s *SyncService) snapshotPendingExport(ctx context.Context, mtixDir string) (int64, error) {
	if err := s.migratePendingExports(ctx, mtixDir); err != nil {
		return 0, err
	}
	// This FULL-WAL metadata commit must finish before Store.Export begins.
	return s.store.SnapshotExportRequest(ctx)
}

// marshalBoard serializes the export for publication (FR-15.3).
func (s *SyncService) marshalBoard(data *sqlite.ExportData) ([]byte, error) {
	if s.marshalExport != nil {
		return s.marshalExport(data)
	}
	return json.MarshalIndent(data, "", "  ")
}

// publishExport writes the board to tasks.json (FR-15.3). An automatic export
// of an unchanged board serializes nothing and keeps the published bytes, so
// it no longer reports marshal errors; a changed board is serialized once and
// a marshal error is returned wrapped with nothing written (MTIX-130.20).
func (s *SyncService) publishExport(ctx context.Context, mtixDir string, start time.Time, automatic bool) error {
	tasksPath := filepath.Join(mtixDir, "tasks.json")

	// MTIX-130.20.2: read the change token BEFORE the export, and skip every
	// piece of whole-board work when nothing exported changed since the last
	// publication. Any doubt falls through to the full pass below.
	token := s.readExportToken(ctx)
	if automatic && s.unchangedSincePublication(ctx, mtixDir, token) {
		s.logger.Debug("sync_export_skipped_unchanged", "event", "sync_export_skipped_unchanged")
		return nil
	}

	// Step 1: Export current DB state.
	exportData, err := s.readBoard(ctx)
	if err != nil {
		return fmt.Errorf("export for auto-export: %w", err)
	}

	// FR-15.3 (MTIX-150): elapsed time alone is not a board change. Keep
	// exact published bytes while completing the same durability bookkeeping.
	if automatic {
		// Stat before the read: the recorded stat then never describes a file newer than its bytes.
		// #nosec G703 -- fixed tasks.json under the caller-selected local project.
		statBefore, _ := os.Stat(tasksPath)
		published, matchErr := matchingPublishedExportWith(s.publishedReader(), tasksPath, exportData)
		if matchErr != nil {
			return matchErr
		}
		if published != nil {
			return s.recordUnchangedExport(ctx, mtixDir, published, exportData, publicationStamp{token: token, info: statBefore})
		}
	}

	// Step 2: Marshal to indented JSON for readability and determinism,
	// after the unchanged check so a board that keeps its bytes is never
	// serialized under the exclusive lock (MTIX-130.20).
	jsonBytes, err := s.marshalBoard(exportData)
	if err != nil {
		return fmt.Errorf("marshal export data: %w", err)
	}

	// Step 3: Atomic write via temp file + rename per FR-15.3c.
	info, err := writeFileAtomicallyInfo(tasksPath, jsonBytes)
	if err != nil {
		return err
	}

	// Step 4: Update file hash per FR-15.3d.
	fileHash := fmt.Sprintf("%x", sha256.Sum256(jsonBytes))
	dbHash, err := s.publishExportHashes(ctx, mtixDir, fileHash, exportData)
	if err != nil {
		return err
	}

	if err := syncExportPublicationWithSync(mtixDir, s.syncDirectory); err != nil {
		return err
	}
	// The stat is of the final path, after the rename and the directory sync.
	s.recordPublication(ctx, publicationStamp{token: token, fileHash: fileHash, dbHash: dbHash, info: finalPublishedStat(tasksPath, info, fileHash)})
	elapsed := time.Since(start)
	s.logger.Debug("sync_export_completed",
		"event", "sync_export_completed",
		"file_hash", fileHash,
		"node_count", exportData.NodeCount,
		"file_size", len(jsonBytes),
		"duration_ms", elapsed.Milliseconds())

	return nil
}

// publishExportHashes records the baseline from the exact published snapshot,
// never a second export that could include a later writer commit.
func (s *SyncService) publishExportHashes(ctx context.Context, mtixDir, fileHash string, data *sqlite.ExportData) (string, error) {
	hashPath := filepath.Join(mtixDir, "data", "sync.sha256")
	dbHashPath := filepath.Join(mtixDir, "data", "sync-db.sha256")
	if err := s.writeHashFile(hashPath, fileHash); err != nil {
		return "", err
	}

	// Step 4b: Store export hash in meta table for redundant import detection.
	// Sibling agents sharing this DB will see this hash and skip import.
	if _, metaErr := s.store.WriteDB().ExecContext(ctx,
		"INSERT OR REPLACE INTO meta (key, value) VALUES ('last_export_hash', ?)",
		fileHash,
	); metaErr != nil {
		return "", fmt.Errorf("write last_export_hash to meta: %w", metaErr)
	}

	// Step 5: Update DB hash for conflict detection per FR-15.2h.
	dbHash, hashErr := exportHash(data, formCurrent)
	if hashErr != nil {
		return "", fmt.Errorf("db hash after auto-export: %w", hashErr)
	}
	// #nosec G703 -- dbHashPath is fixed data/sync-db.sha256 under the caller-selected local project; exported content supplies only hash bytes.
	if err := os.WriteFile(dbHashPath, []byte(dbHash), 0644); err != nil {
		return "", fmt.Errorf("write db hash: %w", err)
	}

	return dbHash, nil
}

// readBoard exports the whole board through the injectable seam.
func (s *SyncService) readBoard(ctx context.Context) (*sqlite.ExportData, error) {
	if s.exportBoardData != nil {
		return s.exportBoardData(ctx)
	}
	return s.store.Export(ctx, "", "")
}

// publishedReader returns the reader of the published tasks.json.
func (s *SyncService) publishedReader() func(string) ([]byte, error) {
	if s.readPublished != nil {
		return s.readPublished
	}
	return os.ReadFile
}
