// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// Tests that the relay lifecycle commands record and protect this peer's
// verified copy of relay.json (FR-21 5.6, MTIX-291.1).
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/relay/metadata"
	"github.com/hyper-swe/mtix/internal/sync/pushlock"
)

const foreignRelayID = "01a0238b-d7d5-77cc-95c6-98a472ed9999"

// readTestCopy reads the copy this peer recorded.
func readTestCopy(t *testing.T) (*metadata.Relay, metadata.Binding) {
	t.Helper()
	doc, bind, err := metadata.ReadVerified(relayVerifiedDir())
	require.NoError(t, err)
	return doc, bind
}

// forgetTestCopy removes the stored copy, as on a peer attached before this
// feature existed.
func forgetTestCopy(t *testing.T) {
	t.Helper()
	for _, name := range []string{metadata.VerifiedCopyName, metadata.VerifiedBindingName} {
		require.NoError(t, os.Remove(filepath.Join(relayVerifiedDir(), name)))
	}
}

// writeCloneRelayRecord gives a snapshot-only fixture relay the relay.json that
// clone import now verifies (FR-21 5.6): unauthenticated, project TEST.
func writeCloneRelayRecord(t *testing.T, dir string) {
	t.Helper()
	setDiagnosticConfig(t, "sync.relay.require_auth", "false")
	doc, err := metadata.Init(metadata.InitConfig{
		RelayID: "01a0238b-d7d5-77cc-95c6-98a472ed7803", CreatedAt: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC),
		CreatedBy: "0123456789abcdef", Projects: []metadata.Project{{Prefix: "TEST", FirstEventHash: "clone-fixture"}},
	})
	require.NoError(t, err)
	require.NoError(t, metadata.Write(dir, doc))
}

// foreignDoc is a valid record of another relay.
func foreignDoc(t *testing.T) *metadata.Relay {
	t.Helper()
	doc, err := metadata.Init(metadata.InitConfig{
		RelayID: foreignRelayID, CreatedAt: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC),
		CreatedBy: diagnosticSelf, Projects: []metadata.Project{{Prefix: "TEST", FirstEventHash: "zz"}},
		Authenticated: true,
	})
	require.NoError(t, err)
	return doc
}

// rewriteMedium replaces relay.json with doc, bypassing the append-only check.
func rewriteMedium(t *testing.T, dir string, doc *metadata.Relay) {
	t.Helper()
	body, err := json.MarshalIndent(doc, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, metadata.FileName), body, 0o600))
}

func TestRelayInit_RecordsVerifiedCopy(t *testing.T) {
	dir := initCommandRelay(t, true)
	realDir, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)

	doc, bind := readTestCopy(t)
	medium, err := metadata.Read(dir)
	require.NoError(t, err)
	require.Equal(t, medium.RelayID, doc.RelayID)
	require.Equal(t, "init", bind.SavedBy)
	require.Equal(t, realDir, bind.RelayDir)
	info, err := os.Stat(filepath.Join(relayVerifiedDir(), metadata.VerifiedCopyName))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestRelayInit_ForeignCopy_ReplacesCopyAfterCreate(t *testing.T) {
	initTestApp(t)
	cacheCollisionMachineHash(t)
	setDiagnosticConfig(t, "sync.relay.peer_id", diagnosticSelf)
	require.NoError(t, runCreate("Foreign copy history", "", "", 3, "", "", "", "", ""))
	other := t.TempDir()
	require.NoError(t, metadata.SaveVerified(relayVerifiedDir(), foreignDoc(t),
		metadata.Binding{RelayDir: other, SavedBy: "attach"}, metadata.SaveCreate))

	dir := t.TempDir()
	_, stderr, err := relayCommandOutput(newRelayInitCmd(), dir)
	require.NoError(t, err)
	doc, bind := readTestCopy(t)
	require.NotEqual(t, foreignRelayID, doc.RelayID)
	require.Equal(t, "init", bind.SavedBy)
	require.Contains(t, stderr, foreignRelayID)
	require.Contains(t, stderr, doc.RelayID)
}

func TestRelayInit_SaveFails_WarnsAndSucceeds(t *testing.T) {
	initTestApp(t)
	cacheCollisionMachineHash(t)
	setDiagnosticConfig(t, "sync.relay.peer_id", diagnosticSelf)
	require.NoError(t, runCreate("Save failure history", "", "", 3, "", "", "", "", ""))
	require.NoError(t, os.MkdirAll(relayVerifiedDir(), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "elsewhere"),
		filepath.Join(relayVerifiedDir(), metadata.VerifiedCopyName)))

	dir := t.TempDir()
	_, stderr, err := relayCommandOutput(newRelayInitCmd(), dir)
	require.NoError(t, err, "a save failure after the medium write is a warning, not a failure")
	require.Contains(t, stderr, "verified copy not recorded")
	require.Contains(t, stderr, "fix: run mtix sync relay tick")
	_, readErr := metadata.Read(dir)
	require.NoError(t, readErr, "the relay was created")
}

func TestRelayAttach_RelativeDir_BindsAbsoluteResolvedPath(t *testing.T) {
	dir := initCommandRelay(t, true)
	forgetTestCopy(t)
	t.Chdir(filepath.Dir(dir))

	_, _, err := relayCommandOutput(newRelayAttachCmd(), filepath.Base(dir))
	require.NoError(t, err)
	realDir, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	_, bind := readTestCopy(t)
	require.Equal(t, realDir, bind.RelayDir, "an absolute, resolved path, never the relative argument")
	require.Equal(t, "attach", bind.SavedBy)
}

func TestRelayAttach_OtherRelayCopy_IsReplacedNamingBothIDs(t *testing.T) {
	dir := initCommandRelay(t, true)
	require.NoError(t, metadata.SaveVerified(relayVerifiedDir(), foreignDoc(t),
		metadata.Binding{RelayDir: t.TempDir(), SavedBy: "attach"}, metadata.SaveReplace))

	_, stderr, err := relayCommandOutput(newRelayAttachCmd(), dir)
	require.NoError(t, err)
	medium, err := metadata.Read(dir)
	require.NoError(t, err)
	doc, _ := readTestCopy(t)
	require.Equal(t, medium.RelayID, doc.RelayID)
	require.Contains(t, stderr, foreignRelayID)
	require.Contains(t, stderr, medium.RelayID)
}

// TestRelayAttach_NonSuccessorMedium_RefusesAndKeepsCopy covers AC3: the stored
// copy is never replaced by a record that is not an extension of it.
func TestRelayAttach_NonSuccessorMedium_RefusesAndKeepsCopy(t *testing.T) {
	dir := initCommandRelay(t, true)
	before, _ := readTestCopy(t)
	medium, err := metadata.Read(dir)
	require.NoError(t, err)
	medium.CreatedBy = "ffffffffffffffff"
	rewriteMedium(t, dir, medium)

	_, _, err = relayCommandOutput(newRelayAttachCmd(), dir)
	require.ErrorIs(t, err, metadata.ErrNotSuccessor)
	require.ErrorContains(t, err, "RELAY_META_CORRUPT")
	require.ErrorContains(t, err, "not an extension of this peer's verified copy")
	after, _ := readTestCopy(t)
	require.Equal(t, before, after)
}

func TestRelayRotateKey_RecordsSuccessorAndRefusesNonSuccessor(t *testing.T) {
	dir := initCommandRelay(t, true)
	out, _, err := relayCommandOutput(newRelayRotateKeyCmd())
	require.NoError(t, err)
	require.Contains(t, out, "Keep key epoch 1 installed on every peer until every peer's mtix sync relay status shows key epoch 2")
	doc, bind := readTestCopy(t)
	cur, _ := doc.CurrentKeyEpoch()
	require.Equal(t, uint16(2), cur)
	require.Equal(t, "rotate-key", bind.SavedBy)

	medium, err := metadata.Read(dir)
	require.NoError(t, err)
	medium.CreatedBy = "ffffffffffffffff"
	rewriteMedium(t, dir, medium)
	_, _, err = relayCommandOutput(newRelayRotateKeyCmd())
	require.ErrorIs(t, err, metadata.ErrNotSuccessor)
	keys, globErr := filepath.Glob(filepath.Join(relayKeysDir(), "*"))
	require.NoError(t, globErr)
	require.Len(t, keys, 2, "no third key epoch was installed")
}

func TestRetirePeer_LegacyNoCopy_RecordsNothing(t *testing.T) {
	dir := initCommandRelay(t, true)
	forgetTestCopy(t)

	_, _, err := relayCommandOutput(newRelayRetirePeerCmd(), diagnosticOther)
	require.NoError(t, err)
	medium, err := metadata.Read(dir)
	require.NoError(t, err)
	require.Equal(t, []string{diagnosticOther}, medium.RetiredPeers)
	_, _, readErr := metadata.ReadVerified(relayVerifiedDir())
	require.ErrorIs(t, readErr, metadata.ErrVerifiedAbsent, "no handshake ran, so no copy is recorded")
}

func TestRetirePeer_WithCopy_SavesTheRosterChange(t *testing.T) {
	initCommandRelay(t, true)
	_, _, err := relayCommandOutput(newRelayRetirePeerCmd(), diagnosticOther)
	require.NoError(t, err)
	doc, bind := readTestCopy(t)
	require.Equal(t, []string{diagnosticOther}, doc.RetiredPeers)
	require.Equal(t, "retire-peer", bind.SavedBy)
}

// TestCanonicalRelayDir_RelativeConfig_ResolvesAgainstProjectRoot covers M3.
func TestCanonicalRelayDir_RelativeConfig_ResolvesAgainstProjectRoot(t *testing.T) {
	initTestApp(t)
	root := filepath.Dir(app.mtixDir)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "shared", "relay"), 0o700))
	want, err := filepath.EvalSymlinks(filepath.Join(root, "shared", "relay"))
	require.NoError(t, err)

	t.Chdir(t.TempDir()) // a different working directory
	got, err := canonicalRelayDir(filepath.Join("shared", "relay"))
	require.NoError(t, err)
	require.Equal(t, want, got)

	_, err = canonicalRelayDir("")
	require.Error(t, err)
}

// TestSaveVerifiedCopy_UnresolvedDir_Refuses covers N4: a directory that does
// not resolve is never bound.
func TestSaveVerifiedCopy_UnresolvedDir_Refuses(t *testing.T) {
	initTestApp(t)
	err := saveVerifiedCopy(foreignDoc(t), filepath.Join(t.TempDir(), "absent"), metadata.SaveCreate, "attach")
	require.ErrorContains(t, err, "does not resolve; not recording a verified copy")
	_, _, readErr := metadata.ReadVerified(relayVerifiedDir())
	require.ErrorIs(t, readErr, metadata.ErrVerifiedAbsent)
}

func TestWithRelayVerifiedLock_Held_RetriesThenRefusesUnchanged(t *testing.T) {
	initTestApp(t)
	held, err := pushlock.AcquireNamed(app.mtixDir, relayVerifiedLockName)
	require.NoError(t, err)
	t.Cleanup(func() { _ = held.Release() })

	sleeps, ran := 0, false
	err = withRelayVerifiedLockUsing(func(d time.Duration) {
		require.Equal(t, relayLockRetryEvery, d)
		sleeps++
	}, func() error { ran = true; return nil })
	require.ErrorContains(t, err, "another relay pass is running; retry")
	require.False(t, ran, "nothing ran before the refusal")
	require.Equal(t, relayLockRetries, sleeps)

	require.NoError(t, held.Release())
	require.NoError(t, withRelayVerifiedLockUsing(func(time.Duration) {}, func() error { ran = true; return nil }))
	require.True(t, ran)
}
