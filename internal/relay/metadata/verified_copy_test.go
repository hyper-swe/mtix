// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package metadata_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/metadata"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/stretchr/testify/require"
)

const (
	copyFile = "relay.verified.json"
	bindFile = "relay.verified.bind.json"
)

// rotated returns doc grown by one key epoch, a legal successor.
func rotated(t *testing.T, doc *metadata.Relay) *metadata.Relay {
	t.Helper()
	next := *doc
	next.KeyEpochs = append([]metadata.KeyEpochBoundary(nil), doc.KeyEpochs...)
	cur, _ := doc.CurrentKeyEpoch()
	require.NoError(t, next.AppendKeyEpoch(cur+1, map[string]uint64{peerA: 7}))
	return &next
}

func baseDoc(t *testing.T) *metadata.Relay {
	t.Helper()
	doc, err := metadata.Init(initConfig())
	require.NoError(t, err)
	return doc
}

func bindFor(t *testing.T, savedBy string) metadata.Binding {
	t.Helper()
	return metadata.Binding{RelayDir: t.TempDir(), SavedBy: savedBy}
}

// TestCheckSuccessor_TableOfRecords is the FR-21 5.6 rule that the stored copy
// is replaced only by a strict extension of itself (MTIX-291.1 AC3).
func TestCheckSuccessor_TableOfRecords(t *testing.T) {
	base := baseDoc(t)
	tests := []struct {
		name   string
		mutate func(*metadata.Relay)
		ok     bool
	}{
		{"equal record", func(*metadata.Relay) {}, true},
		{"appended epoch", func(r *metadata.Relay) { require.NoError(t, r.AppendKeyEpoch(2, nil)) }, true},
		{"retired peer added", func(r *metadata.Relay) { r.RetiredPeers = []string{peerB} }, true},
		{"relay id changed", func(r *metadata.Relay) { r.RelayID = "other" }, false},
		{"created_by changed", func(r *metadata.Relay) { r.CreatedBy = peerB }, false},
		{"mode downgraded", func(r *metadata.Relay) { r.Authenticated = false }, false},
		{"projects changed", func(r *metadata.Relay) { r.Projects[0].FirstEventHash = "ffff" }, false},
		{"epochs dropped", func(r *metadata.Relay) { r.KeyEpochs = nil }, false},
		{"epoch boundary moved", func(r *metadata.Relay) { r.KeyEpochs[0].FromRSByPeer = map[string]uint64{peerA: 3} }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			next := baseDoc(t)
			tt.mutate(next)
			err := base.CheckSuccessor(next)
			if tt.ok {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, metadata.ErrNotSuccessor)
			require.ErrorIs(t, err, metadata.ErrRelayCorrupt, "a refused medium record carries RELAY_META_CORRUPT")
			require.Equal(t, metadata.CodeMetaCorrupt, metadata.CodeOf(err))
		})
	}
}

// TestSaveVerified_CreateWritesPrivateCopyAndBinding covers AC1: 0600 files in
// a 0700 directory, a binding naming the relay and the canonical directory.
func TestSaveVerified_CreateWritesPrivateCopyAndBinding(t *testing.T) {
	local := filepath.Join(t.TempDir(), "relay")
	doc := baseDoc(t)
	bind := bindFor(t, "attach")

	require.NoError(t, metadata.SaveVerified(local, doc, bind, metadata.SaveCreate))

	for _, name := range []string{copyFile, bindFile} {
		info, err := os.Lstat(filepath.Join(local, name))
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), name)
	}
	dirInfo, err := os.Stat(local)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())

	got, gotBind, err := metadata.ReadVerified(local)
	require.NoError(t, err)
	require.Equal(t, doc.RelayID, got.RelayID)
	require.Equal(t, doc.RelayID, gotBind.RelayID)
	require.Equal(t, bind.RelayDir, gotBind.RelayDir)
	require.Equal(t, "attach", gotBind.SavedBy)
	require.Len(t, gotBind.CopySHA256, 64)
}

// TestSaveVerified_CreateMode_RefusesWhenCopyExists keeps the create rule inside
// SaveVerified, not in a caller (N5).
func TestSaveVerified_CreateMode_RefusesWhenCopyExists(t *testing.T) {
	local := filepath.Join(t.TempDir(), "relay")
	doc := baseDoc(t)
	bind := bindFor(t, "tick")
	require.NoError(t, metadata.SaveVerified(local, doc, bind, metadata.SaveCreate))

	err := metadata.SaveVerified(local, doc, bind, metadata.SaveCreate)
	require.ErrorIs(t, err, metadata.ErrVerifiedExists)
}

// TestSaveVerified_SuccessorMode covers replacing, idempotence and refusal.
func TestSaveVerified_SuccessorMode(t *testing.T) {
	local := filepath.Join(t.TempDir(), "relay")
	doc := baseDoc(t)
	bind := bindFor(t, "attach")
	require.NoError(t, metadata.SaveVerified(local, doc, bind, metadata.SaveCreate))

	next := rotated(t, doc)
	require.NoError(t, metadata.SaveVerified(local, next, bind, metadata.SaveSuccessor))
	got, _, err := metadata.ReadVerified(local)
	require.NoError(t, err)
	require.Len(t, got.KeyEpochs, 2)

	require.NoError(t, metadata.SaveVerified(local, next, bind, metadata.SaveSuccessor), "equal record is a no-op")

	err = metadata.SaveVerified(local, doc, bind, metadata.SaveSuccessor)
	require.ErrorIs(t, err, metadata.ErrNotSuccessor, "a regressed record never replaces the copy")
	got, _, err = metadata.ReadVerified(local)
	require.NoError(t, err)
	require.Len(t, got.KeyEpochs, 2, "the stored copy is untouched after a refusal")
}

// TestSaveVerified_SuccessorMode_RebindsEqualRecord keeps a moved relay's copy
// while updating the bound directory (row 6).
func TestSaveVerified_SuccessorMode_RebindsEqualRecord(t *testing.T) {
	local := filepath.Join(t.TempDir(), "relay")
	doc := baseDoc(t)
	require.NoError(t, metadata.SaveVerified(local, doc, bindFor(t, "attach"), metadata.SaveCreate))

	moved := bindFor(t, "tick")
	require.NoError(t, metadata.SaveVerified(local, doc, moved, metadata.SaveSuccessor))
	_, gotBind, err := metadata.ReadVerified(local)
	require.NoError(t, err)
	require.Equal(t, moved.RelayDir, gotBind.RelayDir)
}

// TestSaveVerified_SuccessorMode_NoCopyRefuses: successor of nothing is not a save.
func TestSaveVerified_SuccessorMode_NoCopyRefuses(t *testing.T) {
	local := filepath.Join(t.TempDir(), "relay")
	err := metadata.SaveVerified(local, baseDoc(t), bindFor(t, "tick"), metadata.SaveSuccessor)
	require.ErrorIs(t, err, metadata.ErrVerifiedAbsent)
}

// TestSaveVerified_ReplaceMode replaces only a copy of ANOTHER relay.
func TestSaveVerified_ReplaceMode(t *testing.T) {
	local := filepath.Join(t.TempDir(), "relay")
	doc := baseDoc(t)
	require.NoError(t, metadata.SaveVerified(local, doc, bindFor(t, "attach"), metadata.SaveCreate))

	other := baseDoc(t)
	other.RelayID = "another-relay"
	require.NoError(t, metadata.SaveVerified(local, other, bindFor(t, "attach"), metadata.SaveReplace))
	got, _, err := metadata.ReadVerified(local)
	require.NoError(t, err)
	require.Equal(t, "another-relay", got.RelayID)

	// The same relay_id behaves as a successor: a regression is refused.
	rot := rotated(t, other)
	require.NoError(t, metadata.SaveVerified(local, rot, bindFor(t, "attach"), metadata.SaveReplace))
	err = metadata.SaveVerified(local, other, bindFor(t, "attach"), metadata.SaveReplace)
	require.ErrorIs(t, err, metadata.ErrNotSuccessor)
}

// TestSaveVerified_UnresolvedDir_Refuses: a relative bound dir is never recorded (N4).
func TestSaveVerified_UnresolvedDir_Refuses(t *testing.T) {
	local := filepath.Join(t.TempDir(), "relay")
	bind := metadata.Binding{RelayDir: "relative/dir", SavedBy: "attach"}
	err := metadata.SaveVerified(local, baseDoc(t), bind, metadata.SaveCreate)
	require.Error(t, err)
	require.Contains(t, err.Error(), "does not resolve")
	_, statErr := os.Lstat(filepath.Join(local, copyFile))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

// TestSaveVerified_RefusesInvalidRecordAndSavedBy: nothing invalid reaches disk.
func TestSaveVerified_RefusesInvalidRecordAndSavedBy(t *testing.T) {
	local := filepath.Join(t.TempDir(), "relay")
	bad := baseDoc(t)
	bad.RelayID = ""
	require.Error(t, metadata.SaveVerified(local, bad, bindFor(t, "attach"), metadata.SaveCreate))
	require.Error(t, metadata.SaveVerified(local, baseDoc(t), bindFor(t, ""), metadata.SaveCreate))
}

// TestReadVerified_Absent distinguishes no copy from a bad one.
func TestReadVerified_Absent(t *testing.T) {
	_, _, err := metadata.ReadVerified(filepath.Join(t.TempDir(), "relay"))
	require.ErrorIs(t, err, metadata.ErrVerifiedAbsent)
}

// TestReadVerified_RefusesTamperedAndUnsafeFiles covers fail-closed reads: a
// binding that does not match the copy, a symlink, group-writable files and a
// wide directory are all "no usable copy" carrying RELAY_META_CORRUPT.
func TestReadVerified_RefusesTamperedAndUnsafeFiles(t *testing.T) {
	tests := []struct {
		name   string
		damage func(t *testing.T, local string)
	}{
		{"copy bytes changed", func(t *testing.T, local string) {
			p := filepath.Join(local, copyFile)
			require.NoError(t, os.WriteFile(p, []byte("{}\n"), 0o600))
		}},
		{"binding missing", func(t *testing.T, local string) {
			require.NoError(t, os.Remove(filepath.Join(local, bindFile)))
		}},
		{"binding names another relay", func(t *testing.T, local string) {
			p := filepath.Join(local, bindFile)
			require.NoError(t, os.WriteFile(p, []byte(`{"relay_id":"x","relay_dir":"/a","copy_sha256":"00","saved_by":"tick"}`), 0o600))
		}},
		{"copy group writable", func(t *testing.T, local string) {
			require.NoError(t, os.Chmod(filepath.Join(local, copyFile), 0o660))
		}},
		{"directory too open", func(t *testing.T, local string) {
			require.NoError(t, os.Chmod(local, 0o755))
		}},
		{"copy is a symlink", func(t *testing.T, local string) {
			p := filepath.Join(local, copyFile)
			body, err := os.ReadFile(p)
			require.NoError(t, err)
			target := filepath.Join(t.TempDir(), "elsewhere.json")
			require.NoError(t, os.WriteFile(target, body, 0o600))
			require.NoError(t, os.Remove(p))
			require.NoError(t, os.Symlink(target, p))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			local := filepath.Join(t.TempDir(), "relay")
			require.NoError(t, metadata.SaveVerified(local, baseDoc(t), bindFor(t, "attach"), metadata.SaveCreate))
			tt.damage(t, local)

			_, _, err := metadata.ReadVerified(local)
			require.ErrorIs(t, err, metadata.ErrVerifiedUnusable)
			require.Equal(t, metadata.CodeMetaCorrupt, metadata.CodeOf(err))
			require.NotErrorIs(t, err, metadata.ErrVerifiedAbsent)
		})
	}
}

// TestSaveVerified_RefusesSymlinkAtTarget: an atomic rename never follows a link.
func TestSaveVerified_RefusesSymlinkAtTarget(t *testing.T) {
	local := filepath.Join(t.TempDir(), "relay")
	require.NoError(t, os.MkdirAll(local, 0o700))
	victim := filepath.Join(t.TempDir(), "victim")
	require.NoError(t, os.WriteFile(victim, []byte("keep"), 0o600))
	require.NoError(t, os.Symlink(victim, filepath.Join(local, copyFile)))

	err := metadata.SaveVerified(local, baseDoc(t), bindFor(t, "attach"), metadata.SaveReplace)
	require.Error(t, err)
	body, readErr := os.ReadFile(victim)
	require.NoError(t, readErr)
	require.Equal(t, "keep", string(body))
}

// TestRead_MediumFailureIsClassifiedUnreadable: lstat and read failures carry
// RELAY_MEDIUM_UNREADABLE, never a record verdict (F8).
func TestRead_MediumFailureIsClassifiedUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not constrain root")
	}
	dir := t.TempDir()
	require.NoError(t, metadata.Write(dir, baseDoc(t)))
	path := filepath.Join(dir, metadata.FileName)
	require.NoError(t, os.Chmod(path, 0o000))
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })

	_, err := metadata.Read(dir)
	require.ErrorIs(t, err, segment.ErrMediumUnreadable)
	require.Equal(t, segment.CodeMediumUnreadable, segment.CodeOf(err))
	require.NotErrorIs(t, err, metadata.ErrRelayCorrupt)
}
