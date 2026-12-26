// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// matchingPublishedExport compares actual valid disk content, not a cached
// baseline (FR-15.3, MTIX-150). Missing, invalid and older-form files still need
// publication; automatic export's ownership/refusal guard runs before this.
func matchingPublishedExport(path string, current *sqlite.ExportData) ([]byte, error) {
	return matchingPublishedExportWith(os.ReadFile, path, current)
}

// matchingPublishedExportWith is matchingPublishedExport with the file reader
// injected, so a test can count reads of the published board.
func matchingPublishedExportWith(read func(string) ([]byte, error), path string, current *sqlite.ExportData) ([]byte, error) {
	// #nosec G703 -- fixed tasks.json under the caller-selected local project; no received content controls this path.
	raw, err := read(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read published export: %w", err)
	}
	previous, err := sqlite.DecodeExportData(bytes.NewReader(raw))
	if err != nil || previous.SchemaVersion != current.SchemaVersion {
		return nil, nil
	}
	if validationErr := sqlite.ValidateExport(previous); validationErr != nil {
		return nil, nil
	}
	oldHash, err := exportHash(previous, formCurrent)
	if err != nil {
		return nil, fmt.Errorf("hash published export content: %w", err)
	}
	newHash, err := exportHash(current, formCurrent)
	if err != nil {
		return nil, fmt.Errorf("hash current export content: %w", err)
	}
	if oldHash != newHash {
		return nil, nil
	}
	return raw, nil
}

// recordUnchangedExport retains raw file-hash semantics and repairs metadata
// before exportBoardPass retires its pending cutoff (FR-15.3d, MTIX-150). The
// hashes were computed by prepareExport, outside the lock (MTIX-130.20.5).
func (s *SyncService) recordUnchangedExport(ctx context.Context, dir string, prep *preparedExport) error {
	if err := s.writeExportHashes(ctx, dir, prep.fileHash, prep.dbHash); err != nil {
		return err
	}
	if err := syncExportPublicationWithSync(dir, s.syncDirectory); err != nil {
		return err
	}
	s.recordPublication(ctx, publicationStamp{token: prep.token, fileHash: prep.fileHash, dbHash: prep.dbHash, info: prep.statBefore})
	return nil
}
