// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// Tests the doctor's "relay record" row and the status fields that expose the
// verified copy (FR-21 5.6, MTIX-291.1). Every branch is read through --json.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/relay/metadata"
)

// initRecordRelay is initCommandRelay plus this peer's own segments directory,
// which a mounted relay has and doctor's reachability row needs.
func initRecordRelay(t *testing.T) string {
	t.Helper()
	dir := initCommandRelay(t, true)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "peers", diagnosticSelf, "segments"), 0o700))
	return dir
}

// recordRowJSON runs the relay checks and returns the "relay record" row as
// --json would carry it.
func recordRowJSON(t *testing.T) DoctorCheck {
	t.Helper()
	report := appendRelayChecks(t.Context(), DoctorReport{})
	raw, err := json.Marshal(report)
	require.NoError(t, err)
	var back DoctorReport
	require.NoError(t, json.Unmarshal(raw, &back))
	for _, row := range back.Checks {
		if row.Name == relayRecordRow {
			return row
		}
	}
	t.Fatalf("no %q row in %s", relayRecordRow, raw)
	return DoctorCheck{}
}

func TestDoctorRelayRecord_Healthy_PrintsPinnedRelayAndAnchor(t *testing.T) {
	dir := initRecordRelay(t)
	row := recordRowJSON(t)
	medium, err := metadata.Read(dir)
	require.NoError(t, err)
	require.True(t, row.Pass)
	require.False(t, row.Warn)
	require.Contains(t, row.Detail, "verified copy current")
	require.Contains(t, row.Detail, "pinned relay_id "+medium.RelayID, "M1: the pinned relay id is shown")
	require.Contains(t, row.Detail, "first-event anchor TEST=", "M1: the pinned anchor is shown")
	require.NotContains(t, row.Detail, "key epoch 1 ", "no key material")
}

func TestDoctorRelayRecord_LegacyDivergedAnchor_WarnsWithVerifyFailedFix(t *testing.T) {
	dir := initRecordRelay(t)
	forgetTestCopy(t)
	medium, err := metadata.Read(dir)
	require.NoError(t, err)
	medium.Projects[0].FirstEventHash = "different-history"
	rewriteMedium(t, dir, medium)

	row := recordRowJSON(t)
	require.True(t, row.Pass, "a legacy peer runs as before")
	require.True(t, row.Warn)
	require.Contains(t, row.Detail, "RELAY_HISTORY_DIVERGED: no verified copy recorded: the handshake failed")
	require.Equal(t, relayMetaVerifyFailedRecovery, row.Fix)
	_, _, readErr := metadata.ReadVerified(relayVerifiedDir())
	require.ErrorIs(t, readErr, metadata.ErrVerifiedAbsent, "doctor records nothing")
}

func TestDoctorRelayRecord_LegacyMediumRefused_FailsWithLegacyFix(t *testing.T) {
	dir := initRecordRelay(t)
	forgetTestCopy(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, metadata.FileName), []byte("{broken"), 0o600))

	row := recordRowJSON(t)
	require.False(t, row.Pass)
	require.Contains(t, row.Detail, "This peer has no verified copy, so relay data flow on this peer stops until relay.json is repaired")
	require.Equal(t, relayMetaLegacyRecovery, row.Fix)
}

func TestDoctorRelayRecord_MediumRefused_FallsBackAndFailsLoudly(t *testing.T) {
	dir := initRecordRelay(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "peers", diagnosticSelf, "segments"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, metadata.FileName), []byte("{broken"), 0o600))

	row := recordRowJSON(t)
	require.False(t, row.Pass)
	require.Contains(t, row.Detail, "RELAY_META_CORRUPT: relay.json on the medium is refused")
	require.Contains(t, row.Detail, "keeps publishing and ingesting from its verified copy (.mtix/relay/relay.verified.json, key epoch 1")
	require.Equal(t, relayMetaFallbackRecovery, row.Fix)
}

func TestDoctorRelayRecord_RelayIDChangedAtBoundDir_PrintsReinitBranch(t *testing.T) {
	dir := initRecordRelay(t)
	rewriteMedium(t, dir, foreignDoc(t))

	row := recordRowJSON(t)
	require.False(t, row.Pass)
	require.Contains(t, row.Detail, foreignRelayID)
	require.Equal(t, relayMetaReinitRecovery, row.Fix)
}

func TestDoctorRelayRecord_MovedDir_PrintsMovedBranch(t *testing.T) {
	initRecordRelay(t)
	moved, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, metadata.Write(moved, foreignDoc(t)))
	require.NoError(t, os.MkdirAll(filepath.Join(moved, "peers", diagnosticSelf, "segments"), 0o700))
	setDiagnosticConfig(t, "sync.relay.dir", moved)

	row := recordRowJSON(t)
	require.False(t, row.Pass)
	require.Contains(t, row.Detail, "bound to another directory")
	require.Equal(t, relayMetaMovedRecovery, row.Fix)
}

func TestDoctorRelayRecord_WrongSameIDCopy_PrintsWrongCopyFix(t *testing.T) {
	dir := initRecordRelay(t)
	medium, err := metadata.Read(dir)
	require.NoError(t, err)
	medium.Projects[0].FirstEventHash = "the-medium-differs"
	rewriteMedium(t, dir, medium)

	row := recordRowJSON(t)
	require.False(t, row.Pass)
	require.Contains(t, row.Detail, "differ in projects")
	require.Equal(t, relayMetaWrongCopyRecovery, row.Fix)
}

func TestDoctorRelayRecord_UnusableCopy_FailsNamingTheLocalFile(t *testing.T) {
	initRecordRelay(t)
	require.NoError(t, os.Chmod(filepath.Join(relayVerifiedDir(), metadata.VerifiedCopyName), 0o666)) //nolint:gosec // test: a group- and world-writable copy must be refused

	row := recordRowJSON(t)
	require.False(t, row.Pass)
	require.Contains(t, row.Detail, "relay.verified.json")
	require.Contains(t, row.Fix, "chmod 600")
}

func TestRelayStatus_Fallback_ShowsMetaSourceAndFailure(t *testing.T) {
	dir := initRecordRelay(t)
	healthy, err := collectRelayStatus(t.Context())
	require.NoError(t, err)
	require.Equal(t, metadata.SourceMedium, healthy.MetaSource)
	require.Nil(t, healthy.MetaFallback)

	require.NoError(t, os.MkdirAll(filepath.Join(dir, "peers", diagnosticSelf, "segments"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, metadata.FileName), []byte("{broken"), 0o600))
	rep, err := collectRelayStatus(t.Context())
	require.NoError(t, err)
	require.Equal(t, metadata.SourceVerifiedCopy, rep.MetaSource)
	require.NotNil(t, rep.MetaFallback)
	require.Equal(t, metadata.CodeMetaCorrupt, rep.MetaFallback.Code)
	raw, err := json.Marshal(rep)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"meta_source":"verified_copy"`)
	require.Contains(t, string(raw), `"meta_fallback"`)
}
