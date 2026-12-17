// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package metadata_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/metadata"
	"github.com/stretchr/testify/require"
)

// savedCopy records baseDoc as the verified copy in a fresh local directory
// and returns that directory (FR-21 section 5.6, MTIX-64.9.5.2).
func savedCopy(t *testing.T) string {
	t.Helper()
	local := filepath.Join(t.TempDir(), "relay")
	require.NoError(t, metadata.SaveVerified(local, baseDoc(t), bindFor(t, "attach"), metadata.SaveCreate))
	return local
}

// TestVerifiedCopyRefusal_Error_NamesCodeAndCause pins the operator text of
// the two verified-copy refusals: RELAY_META_CORRUPT first, then the cause,
// and errors.Is still reaching every sentinel (FR-21 section 5.6).
func TestVerifiedCopyRefusal_Error_NamesCodeAndCause(t *testing.T) {
	tests := []struct {
		name  string
		run   func(t *testing.T) (string, error)
		is    []error
		isNot error
	}{
		{
			name: "successor save of a changed created_by",
			run: func(t *testing.T) (string, error) {
				local := savedCopy(t)
				next := baseDoc(t)
				next.CreatedBy = peerB
				err := metadata.SaveVerified(local, next, bindFor(t, "tick"), metadata.SaveSuccessor)
				return "RELAY_META_CORRUPT: not an extension of this peer's verified copy: " +
					"relay record field is immutable after init: created_by", err
			},
			is:    []error{metadata.ErrNotSuccessor, metadata.ErrRelayCorrupt, metadata.ErrRelayImmutable},
			isNot: metadata.ErrVerifiedUnusable,
		},
		{
			name: "successor check of no record",
			run: func(t *testing.T) (string, error) {
				return "RELAY_META_CORRUPT: not an extension of this peer's verified copy: no record",
					baseDoc(t).CheckSuccessor(nil)
			},
			is:    []error{metadata.ErrNotSuccessor, metadata.ErrRelayCorrupt},
			isNot: metadata.ErrRelayImmutable,
		},
		{
			name: "copy directory open to other users",
			run: func(t *testing.T) (string, error) {
				local := savedCopy(t)
				require.NoError(t, os.Chmod(local, 0o755))
				_, _, err := metadata.ReadVerified(local)
				return "RELAY_META_CORRUPT: this peer's verified relay copy is unusable: " + local +
					" is open to other users (fix: chmod 600 " + filepath.Join(local, copyFile) + " " +
					filepath.Join(local, bindFile) + "; chmod 700 " + local + ")", err
			},
			is:    []error{metadata.ErrVerifiedUnusable, metadata.ErrRelayCorrupt},
			isNot: metadata.ErrNotSuccessor,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want, err := tt.run(t)
			require.Error(t, err)
			require.Equal(t, want, err.Error())
			for _, target := range tt.is {
				require.ErrorIs(t, err, target)
			}
			require.NotErrorIs(t, err, tt.isNot)
			require.Equal(t, metadata.CodeMetaCorrupt, metadata.CodeOf(err))
		})
	}
}

// TestReadVerified_LocalStateDamaged_FailsClosedOrReportsAbsent covers the
// reads that are not a usable copy: an empty directory is "absent", while
// malformed JSON, a local path that is a file or lies under one, and an
// unreadable copy are "unusable" (FR-21 section 5.6, fail closed).
func TestReadVerified_LocalStateDamaged_FailsClosedOrReportsAbsent(t *testing.T) {
	tests := []struct {
		name   string
		local  func(t *testing.T) string
		root   bool // the case relies on permission bits root ignores
		absent bool
		detail func(local string) string
	}{
		{
			name: "directory holds neither file",
			local: func(t *testing.T) string {
				local := filepath.Join(t.TempDir(), "relay")
				require.NoError(t, os.Mkdir(local, 0o700))
				return local
			},
			absent: true,
		},
		{
			name: "copy is not JSON",
			local: func(t *testing.T) string {
				local := savedCopy(t)
				require.NoError(t, os.WriteFile(filepath.Join(local, copyFile), []byte("not json"), 0o600))
				return local
			},
			detail: func(local string) string { return filepath.Join(local, copyFile) + " is not valid JSON" },
		},
		{
			name: "binding is not JSON",
			local: func(t *testing.T) string {
				local := savedCopy(t)
				require.NoError(t, os.WriteFile(filepath.Join(local, bindFile), []byte("not json"), 0o600))
				return local
			},
			detail: func(local string) string { return filepath.Join(local, bindFile) + " is not valid JSON" },
		},
		{
			name: "local path is a regular file",
			local: func(t *testing.T) string {
				local := filepath.Join(t.TempDir(), "relay")
				require.NoError(t, os.WriteFile(local, []byte("x"), 0o600))
				return local
			},
			detail: func(local string) string { return local + " is not a directory (fix: chmod 700 " + local + ")" },
		},
		{
			name: "local path lies under a regular file",
			local: func(t *testing.T) string {
				file := filepath.Join(t.TempDir(), "file")
				require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
				return filepath.Join(file, "relay")
			},
			detail: func(local string) string { return local + ": lstat " + local + ": not a directory" },
		},
		{
			name: "copy cannot be read",
			local: func(t *testing.T) string {
				local := savedCopy(t)
				p := filepath.Join(local, copyFile)
				require.NoError(t, os.Chmod(p, 0o000))
				t.Cleanup(func() { _ = os.Chmod(p, 0o600) })
				return local
			},
			root:   true,
			detail: func(local string) string { return "read " + filepath.Join(local, copyFile) + ": " },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.root && os.Geteuid() == 0 {
				t.Skip("permission bits do not constrain root")
			}
			local := tt.local(t)
			doc, _, err := metadata.ReadVerified(local)
			require.Nil(t, doc)
			if tt.absent {
				require.ErrorIs(t, err, metadata.ErrVerifiedAbsent)
				require.NotErrorIs(t, err, metadata.ErrVerifiedUnusable)
				return
			}
			require.ErrorIs(t, err, metadata.ErrVerifiedUnusable)
			require.NotErrorIs(t, err, metadata.ErrVerifiedAbsent)
			require.Equal(t, metadata.CodeMetaCorrupt, metadata.CodeOf(err))
			require.Contains(t, err.Error(), "unusable: "+tt.detail(local))
		})
	}
}

// TestSaveVerified_RefusedRequest_WritesNothing covers saves refused before a
// byte is written: a mode outside Create/Successor/Replace, and a local
// directory that cannot be created (FR-21 section 5.6, MTIX-291.1 N5).
func TestSaveVerified_RefusedRequest_WritesNothing(t *testing.T) {
	tests := []struct {
		name  string
		local func(t *testing.T) string
		mode  metadata.SaveMode
		want  string
	}{
		{"mode zero", func(t *testing.T) string { return filepath.Join(t.TempDir(), "relay") },
			metadata.SaveMode(0), "save verified copy: unknown mode 0"},
		{"mode past replace", func(t *testing.T) string { return filepath.Join(t.TempDir(), "relay") },
			metadata.SaveReplace + 1, "save verified copy: unknown mode 4"},
		{"local directory under a regular file", func(t *testing.T) string {
			file := filepath.Join(t.TempDir(), "file")
			require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
			return filepath.Join(file, "relay")
		}, metadata.SaveCreate, "prepare "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			local := tt.local(t)
			err := metadata.SaveVerified(local, baseDoc(t), bindFor(t, "init"), tt.mode)
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.want)
			_, statErr := os.Lstat(filepath.Join(local, copyFile))
			require.Error(t, statErr, "no copy is written")
		})
	}
}

// TestWrite_InvalidRecord_RefusesAndCreatesNothing: relay init never writes a
// record that fails validation (FR-21 section 5, MTIX-64.9.5.2).
func TestWrite_InvalidRecord_RefusesAndCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	doc := baseDoc(t)
	doc.RelayID = ""

	err := metadata.Write(dir, doc)
	require.EqualError(t, err, "write relay record: relay id is required")
	_, statErr := os.Lstat(filepath.Join(dir, metadata.FileName))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}
