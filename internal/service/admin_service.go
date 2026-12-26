// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// BackupResult describes a verified backup per FR-6.3a.
type BackupResult struct {
	Path     string
	Size     int64
	Verified bool
}

// AdminService owns backup, verification and lifecycle per FR-6.3/FR-7.1.
type AdminService struct{ backend *sqlite.Store }

// NewAdminService configures the admin service per FR-6.3.
func NewAdminService(st *sqlite.Store) *AdminService { return &AdminService{backend: st} }

// Backup creates the existing verified backup per FR-6.3a.
func (svc *AdminService) Backup(ctx context.Context, path string) (*BackupResult, error) {
	result, err := svc.backend.Backup(ctx, path)
	if err != nil {
		return nil, wrapAPIOperation("backup database", err)
	}
	return &BackupResult{Path: result.Path, Size: result.Size, Verified: result.Verified}, nil
}

// Close releases database connections after server shutdown per FR-7.1.
func (svc *AdminService) Close() error {
	if err := svc.backend.Close(); err != nil {
		return wrapAPIOperation("close database", err)
	}
	return nil
}

// Export returns an explicit private export, or a journal-free mirror (FR-7.8,
// FR-19.1). The caller identifies the tracked mirror destination.
func (svc *AdminService) Export(ctx context.Context, includeInbox bool) (*sqlite.ExportData, error) {
	if includeInbox {
		return svc.backend.ExportWithInbox(ctx, "", "")
	}
	return svc.backend.Export(ctx, "", "")
}
