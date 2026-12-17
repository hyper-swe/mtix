// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package metadata

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// errInjected is the I/O failure faultFS raises.
var errInjected = errors.New("injected I/O failure")

// faultFS is the real filesystem with one injected failure, for the save
// failures a file mode cannot produce (FR-21 section 5.6, MTIX-64.9.5.2).
type faultFS struct {
	realFS
	tempErr   error
	closeTemp bool // hand out a temp file that is already closed
	renameErr error
	openErr   error
}

// CreateTemp fails, hands out a closed temp file, or creates a real one.
func (f faultFS) CreateTemp(dir, pattern string) (*os.File, error) {
	if f.tempErr != nil {
		return nil, f.tempErr
	}
	tmp, err := f.realFS.CreateTemp(dir, pattern)
	if err != nil || !f.closeTemp {
		return tmp, err
	}
	return tmp, tmp.Close()
}

// Rename fails or renames.
func (f faultFS) Rename(oldpath, newpath string) error {
	if f.renameErr != nil {
		return f.renameErr
	}
	return f.realFS.Rename(oldpath, newpath)
}

// Open fails or opens.
func (f faultFS) Open(name string) (*os.File, error) {
	if f.openErr != nil {
		return nil, f.openErr
	}
	return f.realFS.Open(name)
}

// fsTestDoc is a valid record for the save-failure tests (FR-21 section 5).
func fsTestDoc(t *testing.T) *Relay {
	t.Helper()
	doc, err := Init(InitConfig{
		RelayID:       "01a0238b-d7d5-77cc-95c6-98a472ed7803",
		CreatedAt:     time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
		CreatedBy:     "0123456789abcdef",
		Projects:      []Project{{Prefix: "MTIX", FirstEventHash: "aaaa1111"}},
		Authenticated: true,
	})
	require.NoError(t, err)
	return doc
}

// TestSaveVerified_FilesystemFailure_ReportsTargetAndLeavesNoTemp covers the
// I/O failures of the atomic save: each is reported with the path it hit,
// no temp file is left behind, and an interrupted save never reads as a
// usable copy (FR-21 section 5.6, MTIX-291.1 atomic write).
func TestSaveVerified_FilesystemFailure_ReportsTargetAndLeavesNoTemp(t *testing.T) {
	tests := []struct {
		name     string
		fs       faultFS
		want     func(local string) string
		is       error
		copyLeft bool
	}{
		{
			name: "temp file cannot be created",
			fs:   faultFS{tempErr: errInjected},
			want: func(local string) string { return "create temp in " + local + ": " },
			is:   errInjected,
		},
		{
			name: "temp file write fails",
			fs:   faultFS{closeTemp: true},
			want: func(local string) string { return "write " + filepath.Join(local, VerifiedCopyName) + ": " },
			is:   os.ErrClosed,
		},
		{
			name: "rename over the target fails",
			fs:   faultFS{renameErr: errInjected},
			want: func(local string) string { return "replace " + filepath.Join(local, VerifiedCopyName) + ": " },
			is:   errInjected,
		},
		{
			name:     "directory cannot be opened for sync",
			fs:       faultFS{openErr: errInjected},
			want:     func(local string) string { return "open " + local + " for sync: " },
			is:       errInjected,
			copyLeft: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			local := filepath.Join(t.TempDir(), "relay")
			bind := Binding{RelayDir: t.TempDir(), SavedBy: "attach"}

			err := saveVerified(tt.fs, local, fsTestDoc(t), bind, SaveCreate)
			require.ErrorIs(t, err, tt.is)
			require.Contains(t, err.Error(), tt.want(local))

			temps, globErr := filepath.Glob(filepath.Join(local, ".tmp-*"))
			require.NoError(t, globErr)
			require.Empty(t, temps, "a failed save leaves no temp file")
			_, statErr := os.Lstat(filepath.Join(local, VerifiedCopyName))
			require.Equal(t, tt.copyLeft, statErr == nil, "copy present only when the failure came after its rename")
			_, bindErr := os.Lstat(filepath.Join(local, VerifiedBindingName))
			require.ErrorIs(t, bindErr, os.ErrNotExist, "the binding is written last")

			_, _, readErr := ReadVerified(local)
			if tt.copyLeft {
				require.ErrorIs(t, readErr, ErrVerifiedUnusable, "a copy without its binding is not usable")
				return
			}
			require.ErrorIs(t, readErr, ErrVerifiedAbsent)
		})
	}
}
