// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// preparedExport is everything an export pass computes without the exclusive
// sync lock: the change token read before the board, the board, its bytes and
// both hashes. commitExport publishes it under the lock only if
// preparedIsCurrent still holds (MTIX-130.20.5, FR-15.3).
type preparedExport struct {
	token string
	// skip is true when nothing exported changed since the last publication:
	// there is nothing to write.
	skip bool
	// statBefore is the stat of tasks.json taken before it was read; nil when
	// the file did not exist or the pass skips.
	statBefore os.FileInfo
	data       *sqlite.ExportData
	// unchanged is the published bytes when they already equal the board.
	unchanged []byte
	jsonBytes []byte
	fileHash  string
	dbHash    string
}

// prepareExport builds the publication without writing anything under the
// project: it reads the token BEFORE the board (MTIX-130.20.2), skips all
// whole-board work for an unchanged board, serializes a changed board once
// and hashes it. It needs no lock; the caller revalidates under the lock.
func (s *SyncService) prepareExport(ctx context.Context, mtixDir string, automatic bool) (*preparedExport, error) {
	tasksPath := filepath.Join(mtixDir, "tasks.json")
	prep := &preparedExport{token: s.readExportToken(ctx)}
	if automatic && s.unchangedSincePublication(ctx, mtixDir, prep.token) {
		prep.skip = true
		return prep, nil
	}
	// Stat before the read: the recorded stat then never describes a file newer than its bytes.
	// #nosec G703 -- fixed tasks.json under the caller-selected local project.
	prep.statBefore, _ = os.Stat(tasksPath)
	data, err := s.readBoard(ctx)
	if err != nil {
		return nil, fmt.Errorf("export for auto-export: %w", err)
	}
	prep.data = data
	// FR-15.3 (MTIX-150): elapsed time alone is not a board change. Keep
	// exact published bytes while completing the same durability bookkeeping.
	if automatic {
		raw, matchErr := matchingPublishedExportWith(s.publishedReader(), tasksPath, data)
		if matchErr != nil {
			return nil, matchErr
		}
		prep.unchanged = raw
	}
	return prep, s.hashPrepared(prep)
}

// hashPrepared serializes a changed board once (after the unchanged check, so
// a board that keeps its bytes is never serialized, MTIX-130.20) and computes
// the file and DB hashes, so the lock never covers whole-board hashing.
func (s *SyncService) hashPrepared(prep *preparedExport) error {
	raw := prep.unchanged
	if raw == nil {
		jsonBytes, err := s.marshalBoard(prep.data)
		if err != nil {
			return fmt.Errorf("marshal export data: %w", err)
		}
		prep.jsonBytes, raw = jsonBytes, jsonBytes
	}
	prep.fileHash = fmt.Sprintf("%x", sha256.Sum256(raw))
	dbHash, err := exportHash(prep.data, formCurrent)
	if err != nil {
		return fmt.Errorf("db hash after auto-export: %w", err)
	}
	prep.dbHash = dbHash
	return nil
}

// preparedIsCurrent is the re-check under the lock: the change token still
// equals the one read before the board, and tasks.json is still the file the
// build compared against. A write during the unlocked build moves the token,
// so it is never lost: the caller rebuilds (MTIX-130.20.5). An unknown token
// is never current.
func (s *SyncService) preparedIsCurrent(ctx context.Context, mtixDir string, prep *preparedExport) bool {
	if prep.token == "" || s.readExportToken(ctx) != prep.token {
		return false
	}
	if prep.skip {
		return true
	}
	// #nosec G703 -- fixed tasks.json under the caller-selected local project.
	now, err := os.Stat(filepath.Join(mtixDir, "tasks.json"))
	if prep.statBefore == nil || now == nil || err != nil {
		return prep.statBefore == nil && now == nil
	}
	return os.SameFile(prep.statBefore, now) && prep.statBefore.Size() == now.Size() && prep.statBefore.ModTime().Equal(now.ModTime())
}

// commitExport publishes a prepared export. It is the only part of a pass that
// runs under the exclusive lock: the atomic rename, the hash files and the
// publication record (FR-15.3c, FR-15.3d).
func (s *SyncService) commitExport(ctx context.Context, mtixDir string, prep *preparedExport, start time.Time) error {
	if prep.skip {
		s.logger.Debug("sync_export_skipped_unchanged", "event", "sync_export_skipped_unchanged")
		return nil
	}
	if prep.unchanged != nil {
		return s.recordUnchangedExport(ctx, mtixDir, prep)
	}
	tasksPath := filepath.Join(mtixDir, "tasks.json")
	info, err := writeFileAtomicallyInfo(tasksPath, prep.jsonBytes)
	if err != nil {
		return err
	}
	if err := s.writeExportHashes(ctx, mtixDir, prep.fileHash, prep.dbHash); err != nil {
		return err
	}
	if err := syncExportPublicationWithSync(mtixDir, s.syncDirectory); err != nil {
		return err
	}
	// The stat is of the final path, after the rename and the directory sync.
	s.recordPublication(ctx, publicationStamp{token: prep.token, fileHash: prep.fileHash, dbHash: prep.dbHash, info: finalPublishedStat(tasksPath, info, prep.fileHash)})
	s.logger.Debug("sync_export_completed",
		"event", "sync_export_completed",
		"file_hash", prep.fileHash,
		"node_count", prep.data.NodeCount,
		"file_size", len(prep.jsonBytes),
		"duration_ms", time.Since(start).Milliseconds())
	return nil
}
