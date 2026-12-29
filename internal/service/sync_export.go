// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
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

// exportUnlockedAttempts is how many times a pass builds the board outside the
// exclusive sync lock before it builds under the lock. Each rebuild means a
// write landed during the unlocked build; after that many, the board is busy
// and the pass takes the lock first, which is always correct (MTIX-130.20.5).
const exportUnlockedAttempts = 3

// exportRun is the fixed input of one export pass.
type exportRun struct {
	dir     string
	protect bool
	mode    contendedMode
	start   time.Time
}

// exportAttemptState is what one attempt builds before it takes the sync lock.
type exportAttemptState struct {
	cutoff  int64
	snapErr error
	prep    *preparedExport
}

// publishOutcome is how one locked publication step ended.
type publishOutcome int

const (
	// outcomeNotPublished: nothing was written (guard refusal); err says why or is nil.
	outcomeNotPublished publishOutcome = iota
	// outcomePublished: tasks.json holds the prepared board.
	outcomePublished
	// outcomeStale: a write landed during the unlocked build; build again.
	outcomeStale
)

// exportWithFileLock builds the board snapshot and its bytes OUTSIDE the
// exclusive sync lock, then takes that lock only to re-check the change token,
// compare-and-rename tasks.json and write the hashes (MTIX-130.20.5). One pass
// at a time runs between the request snapshot and its retirement, so a second
// process holds the pass lock (data/export-pass.lock) instead of sync.lock
// while the first marshals; import, pull and every other sync.lock user are
// not blocked. A write during the unlocked build moves the token, so the build
// is discarded and redone: no update is lost. After exportUnlockedAttempts the
// build is done under the sync lock, as it always was. Legacy request files are
// migrated under the sync lock only, so a pass with any builds locked.
func (s *SyncService) exportWithFileLock(ctx context.Context, mtixDir string, protect bool, mode contendedMode) (bool, error) {
	run := exportRun{dir: mtixDir, protect: protect, mode: mode, start: s.clock()}
	passLock, err := s.acquireExportPassLock(ctx, mtixDir, mode)
	if err != nil {
		// A skipped pass reports why: an explicit rewrite returns
		// ErrExportLockBusy (MTIX-342), an automatic pass logs the warning,
		// which promises a retry, so a durable request backs it.
		return false, s.skippedExportLock(mtixDir, mode, err)
	}
	defer s.releaseLock(passLock)
	legacy, legacyErr := legacyExportRequests(mtixDir)
	buildLocked := s.buildUnderExportLock || legacyErr != nil || len(legacy) > 0
	if !buildLocked {
		if skipped, probeErr := s.probeSyncLock(ctx, run); skipped {
			return false, probeErr
		}
	}
	for attempt := 0; ; attempt++ {
		done, completed, err := s.exportAttempt(ctx, run, buildLocked || attempt >= exportUnlockedAttempts)
		if done {
			return completed, err
		}
	}
}

// probeSyncLock takes and frees the sync lock once, before any whole-board
// work: a busy lock skips the pass exactly as it did before the build moved
// out of the lock (MTIX-130.19), without building a board nobody can publish.
func (s *SyncService) probeSyncLock(ctx context.Context, run exportRun) (bool, error) {
	probe, err := s.acquireExportLock(ctx, run.dir, run.mode)
	if err != nil {
		return true, s.skippedExportLock(run.dir, run.mode, err)
	}
	s.releaseLock(probe)
	return false, nil
}

// exportAttempt is one pass. done is false only when the unlocked build went
// stale and the caller must try again (the sync lock is released by then).
func (s *SyncService) exportAttempt(ctx context.Context, run exportRun, buildLocked bool) (done, completed bool, err error) {
	st := &exportAttemptState{}
	if !buildLocked {
		if buildErr := s.buildExport(ctx, run, st); buildErr != nil {
			return true, false, buildErr
		}
	}
	outcome, err := s.publishLocked(ctx, run, st, buildLocked)
	switch {
	case err != nil:
		return true, false, errors.Join(st.snapErr, err)
	case outcome == outcomeStale:
		return false, false, nil
	case outcome == outcomeNotPublished:
		return true, false, nil
	}
	// An unreadable request snapshot cannot authorize deleting any requests.
	if st.snapErr != nil {
		return true, true, st.snapErr
	}
	return true, true, s.retireExportSnapshot(ctx, st.cutoff)
}

// buildExport takes the request cutoff, then builds the publication, with no
// sync lock held: the pass lock keeps every other pass out of the snapshot.
func (s *SyncService) buildExport(ctx context.Context, run exportRun, st *exportAttemptState) error {
	st.cutoff, st.snapErr = s.snapshotPendingExport(ctx, run.dir)
	prep, err := s.prepareExport(ctx, run.dir, run.protect)
	if err != nil {
		return errors.Join(st.snapErr, err)
	}
	st.prep = prep
	return nil
}

// publishLocked holds the sync lock for the compare-and-rename only: the
// pulled-board guard, the token re-check and the publication itself.
func (s *SyncService) publishLocked(ctx context.Context, run exportRun, st *exportAttemptState, buildLocked bool) (publishOutcome, error) {
	lockFile, lockErr := s.acquireExportLock(ctx, run.dir, run.mode)
	if lockErr != nil {
		return outcomeNotPublished, s.skippedExportLock(run.dir, run.mode, lockErr)
	}
	defer s.releaseLock(lockFile)
	if run.protect {
		if blocked, err := s.keepPulledBoardUnderLock(ctx, run.dir); blocked || err != nil {
			return outcomeNotPublished, err
		}
	}
	if buildLocked {
		if err := s.buildExport(ctx, run, st); err != nil {
			return outcomeNotPublished, err
		}
	} else if !s.preparedIsCurrent(ctx, run.dir, st.prep) {
		return outcomeStale, nil
	}
	if err := s.commitExport(ctx, run.dir, st.prep, run.start); err != nil {
		return outcomeNotPublished, err
	}
	return outcomePublished, nil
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
// a marshal error is returned wrapped with nothing written (MTIX-130.20). It
// is prepareExport then commitExport, both run by the caller's own lock
// discipline (exportWithFileLock splits them around the lock, MTIX-130.20.5).
func (s *SyncService) publishExport(ctx context.Context, mtixDir string, start time.Time, automatic bool) error {
	prep, err := s.prepareExport(ctx, mtixDir, automatic)
	if err != nil {
		return err
	}
	return s.commitExport(ctx, mtixDir, prep, start)
}

// writeExportHashes writes the file hash, last_export_hash and DB hash of a
// publication whose hashes were computed before the lock was taken.
func (s *SyncService) writeExportHashes(ctx context.Context, mtixDir, fileHash, dbHash string) error {
	hashPath := filepath.Join(mtixDir, "data", "sync.sha256")
	dbHashPath := filepath.Join(mtixDir, "data", "sync-db.sha256")
	if err := s.writeHashFile(hashPath, fileHash); err != nil {
		return err
	}

	// Step 4b: Store export hash in meta table for redundant import detection.
	// Sibling agents sharing this DB will see this hash and skip import.
	if _, metaErr := s.store.WriteDB().ExecContext(ctx,
		"INSERT OR REPLACE INTO meta (key, value) VALUES ('last_export_hash', ?)",
		fileHash,
	); metaErr != nil {
		return fmt.Errorf("write last_export_hash to meta: %w", metaErr)
	}

	// Step 5: Update DB hash for conflict detection per FR-15.2h.
	// #nosec G703 -- dbHashPath is fixed data/sync-db.sha256 under the caller-selected local project; exported content supplies only hash bytes.
	if err := os.WriteFile(dbHashPath, []byte(dbHash), 0644); err != nil {
		return fmt.Errorf("write db hash: %w", err)
	}
	return nil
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
