// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// Tests that `relay clone` import verifies the medium and the stored copy
// before it writes, records the clone-join marker, and records the verified
// copy afterwards (FR-21 5.6, MTIX-291.1).
package main

import (
	"database/sql"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite" // registers the driver the trigger fixtures use

	"github.com/hyper-swe/mtix/internal/relay/metadata"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// cloneJoiner is a fresh project ready to run `relay clone` against relay.
func cloneJoiner(t *testing.T, source, relay string) string {
	t.Helper()
	fresh := t.TempDir()
	mustCLI(t, fresh, "init", "TEST")
	mustCLI(t, fresh, "config", "set", "sync.relay.peer_id", rejoinNewPeer)
	copyRelayKeys(t, source, fresh)
	mustCLI(t, fresh, "config", "set", "sync.relay.dir", relay)
	return fresh
}

// joinerStore opens the joiner's database after its command has exited.
func joinerStore(t *testing.T, project string) *sqlite.Store {
	t.Helper()
	st, err := sqlite.New(filepath.Join(project, ".mtix", "data", "mtix.db"), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// requireNothingImported asserts the joiner's store holds no task.
func requireNothingImported(t *testing.T, project string) {
	t.Helper()
	out := strings.Join(strings.Fields(mustCLI(t, project, "list", "--json")), "")
	require.Contains(t, out, `"total":0`, "nothing was imported")
}

func joinerCopy(project string) (*metadata.Relay, metadata.Binding, error) {
	return metadata.ReadVerified(filepath.Join(project, ".mtix", "relay"))
}

func TestRelayCloneImport_RecordsCloneJoinedMarkerAndCopy(t *testing.T) {
	identityOperatorState(t)
	source, relay := lateJoinerSource(t)
	fresh := cloneJoiner(t, source, relay)
	mustCLI(t, fresh, "sync", "relay", "clone")

	medium, err := metadata.Read(relay)
	require.NoError(t, err)
	doc, bind, err := joinerCopy(fresh)
	require.NoError(t, err)
	require.Equal(t, medium.RelayID, doc.RelayID)
	require.Equal(t, "clone", bind.SavedBy)
	realRelay, err := filepath.EvalSymlinks(relay)
	require.NoError(t, err)
	require.Equal(t, realRelay, bind.RelayDir)
	marker, err := joinerStore(t, fresh).RelayCloneJoined(t.Context())
	require.NoError(t, err)
	require.Equal(t, medium.RelayID, marker)
}

func TestRelayCloneImport_ExistingCopyRegressedMedium_KeepsCopyImportsNothing(t *testing.T) {
	identityOperatorState(t)
	source, relay := lateJoinerSource(t)
	fresh := cloneJoiner(t, source, relay)
	medium, err := metadata.Read(relay)
	require.NoError(t, err)
	ahead := *medium
	ahead.KeyEpochs = append([]metadata.KeyEpochBoundary(nil), medium.KeyEpochs...)
	require.NoError(t, ahead.AppendKeyEpoch(2, map[string]uint64{rejoinOldPeer: 9}))
	realRelay, err := filepath.EvalSymlinks(relay)
	require.NoError(t, err)
	local := filepath.Join(fresh, ".mtix", "relay")
	require.NoError(t, metadata.SaveVerified(local, &ahead,
		metadata.Binding{RelayDir: realRelay, SavedBy: "attach"}, metadata.SaveCreate))

	_, stderr, err := cliIn(t, fresh, "sync", "relay", "clone")
	require.Error(t, err)
	require.Contains(t, stderr, "RELAY_META_CORRUPT")
	require.Contains(t, stderr, "not an extension of this peer's verified copy")
	kept, _, err := joinerCopy(fresh)
	require.NoError(t, err)
	require.Len(t, kept.KeyEpochs, 2, "the copy is never blind-replaced")
	requireNothingImported(t, fresh)
	marker, err := joinerStore(t, fresh).RelayCloneJoined(t.Context())
	require.NoError(t, err)
	require.Empty(t, marker, "refused before the marker was written")
}

func TestRelayCloneImport_ForeignCopy_RefusesBeforeImport(t *testing.T) {
	identityOperatorState(t)
	source, relay := lateJoinerSource(t)
	fresh := cloneJoiner(t, source, relay)
	foreign := foreignDoc(t)
	local := filepath.Join(fresh, ".mtix", "relay")
	require.NoError(t, metadata.SaveVerified(local, foreign,
		metadata.Binding{RelayDir: t.TempDir(), SavedBy: "attach"}, metadata.SaveCreate))
	medium, err := metadata.Read(relay)
	require.NoError(t, err)

	_, stderr, err := cliIn(t, fresh, "sync", "relay", "clone")
	require.Error(t, err)
	require.Contains(t, stderr, foreignRelayID)
	require.Contains(t, stderr, medium.RelayID)
	require.Contains(t, stderr, "nothing was imported")
	requireNothingImported(t, fresh)
}

func TestRelayCloneImport_RefusedMedium_ImportsNothing(t *testing.T) {
	identityOperatorState(t)
	source, relay := lateJoinerSource(t)
	fresh := cloneJoiner(t, source, relay)
	require.NoError(t, os.WriteFile(filepath.Join(relay, metadata.FileName), []byte("{broken"), 0o600))

	_, stderr, err := cliIn(t, fresh, "sync", "relay", "clone")
	require.Error(t, err)
	require.Contains(t, stderr, "RELAY_META_CORRUPT")
	require.Contains(t, stderr, "restore relay.json")
	requireNothingImported(t, fresh)
}

func TestRelayCloneImport_MarkerWriteFails_ImportsNothing(t *testing.T) {
	identityOperatorState(t)
	source, relay := lateJoinerSource(t)
	fresh := cloneJoiner(t, source, relay)
	db, err := sql.Open("sqlite", filepath.Join(fresh, ".mtix", "data", "mtix.db"))
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TRIGGER refuse_clone_marker BEFORE INSERT ON meta
		WHEN NEW.key = 'meta.relay.clone_joined' BEGIN SELECT RAISE(ABORT, 'marker refused'); END`)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	_, stderr, err := cliIn(t, fresh, "sync", "relay", "clone")
	require.Error(t, err)
	require.Contains(t, stderr, "clone-join marker")
	requireNothingImported(t, fresh)
}

func TestRelayCloneImport_ImportFails_ClearsMarker(t *testing.T) {
	identityOperatorState(t)
	source, relay := lateJoinerSource(t)
	fresh := cloneJoiner(t, source, relay)
	snapshots, err := filepath.Glob(filepath.Join(relay, "bootstrap", "*"))
	require.NoError(t, err)
	require.NotEmpty(t, snapshots)
	require.NoError(t, os.WriteFile(snapshots[len(snapshots)-1], []byte("not a snapshot"), 0o600))

	_, _, err = cliIn(t, fresh, "sync", "relay", "clone")
	require.Error(t, err)
	marker, err := joinerStore(t, fresh).RelayCloneJoined(t.Context())
	require.NoError(t, err)
	require.Empty(t, marker, "M2: a marker never outlives a clone that imported nothing")
	_, _, readErr := joinerCopy(fresh)
	require.ErrorIs(t, readErr, metadata.ErrVerifiedAbsent)
}
