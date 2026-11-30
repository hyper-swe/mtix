// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// MTIX-289.1.1 (ADR-003 Addendum C): every child a relay peer creates is
// provisional, and a task the relay carries keeps its id on every peer. A
// relay clone or an import into a relay-attached store must not renumber it,
// or the two peers hold one task under two ids and later edits never meet.

var (
	provChildRe  = regexp.MustCompile(`TEST-1\.u[0-9a-f]+`)
	cleanChildRe = regexp.MustCompile(`"id":\s*"(TEST-1\.[0-9]+)"`)
)

// relayAuthorWithProvisionalChild builds the author peer: a root, a relay, one
// provisional child, a tick and a clone snapshot. It returns the project dir,
// the relay dir and the child's id.
func relayAuthorWithProvisionalChild(t *testing.T) (authorDir, relay, childID string) {
	t.Helper()
	identityOperatorState(t)
	authorDir, relay = t.TempDir(), t.TempDir()
	mustCLI(t, authorDir, "init", "TEST")
	mustCLI(t, authorDir, "create", "Root")
	mustCLI(t, authorDir, "config", "set", "sync.relay.peer_id", rejoinOldPeer)
	mustCLI(t, authorDir, "sync", "relay", "init", relay)
	mustCLI(t, authorDir, "config", "set", "sync.relay.dir", relay)
	out, errOut, err := cliInWithHub(t, authorDir, "", "create", "Child", "--under", "TEST-1")
	require.NoError(t, err, "stdout=%s stderr=%s", out, errOut)
	childID = provChildRe.FindString(mustCLI(t, authorDir, "list", "--json"))
	require.NotEmpty(t, childID, "a relay peer's child is provisional")
	mustCLI(t, authorDir, "sync", "relay", "tick")
	mustCLI(t, authorDir, "sync", "relay", "clone", "--export")
	return authorDir, relay, childID
}

// A joiner that clones the relay snapshot holds the provisional child under the
// id the author gave it, mints no clean child number, and an edit made on
// either side afterwards reaches the other.
func TestRelayClone_ProvisionalChild_KeepsIDAndEditsReachBothPeers(t *testing.T) {
	authorDir, relay, childID := relayAuthorWithProvisionalChild(t)
	joinerDir := t.TempDir()
	mustCLI(t, joinerDir, "init", "TEST")
	mustCLI(t, joinerDir, "config", "set", "sync.relay.peer_id", rejoinOther)
	copyRelayKeys(t, authorDir, joinerDir)
	mustCLI(t, joinerDir, "config", "set", "sync.relay.dir", relay)
	mustCLI(t, joinerDir, "sync", "relay", "clone")

	joinerList := mustCLI(t, joinerDir, "list", "--json")
	require.Contains(t, joinerList, childID, "the joiner holds the child under the relay id")
	require.Empty(t, cleanChildRe.FindAllStringSubmatch(joinerList, -1), "the joiner minted a clean child number")

	mustCLI(t, authorDir, "update", childID, "--title", "edited on author")
	mustCLI(t, authorDir, "sync", "relay", "tick")
	mustCLI(t, joinerDir, "sync", "relay", "tick")
	require.Contains(t, mustCLI(t, joinerDir, "list", "--json"), "edited on author")

	mustCLI(t, joinerDir, "update", childID, "--title", "edited on joiner")
	mustCLI(t, joinerDir, "sync", "relay", "tick")
	mustCLI(t, authorDir, "sync", "relay", "tick")
	require.Contains(t, mustCLI(t, authorDir, "list", "--json"), "edited on joiner")
	quarantine, _, err := cliIn(t, authorDir, "sync", "quarantine", "list", "--json")
	require.NoError(t, err)
	require.NotContains(t, quarantine, "open", "nothing was skipped on the author peer")
}

// mtix import into a store with sync.relay.dir set keeps an incoming
// provisional id (the options it hands the reconcile say so); a store with no
// relay settles it into a clean number, as before. The merge guard refuses a
// merge into a store that syncs, so the option is the second line of defence:
// the rule lives in importOptions, whatever path reaches the reconcile.
func TestImportOptions_RelayAttachedStore_KeepsProvisionalIDs(t *testing.T) {
	tests := []struct {
		name     string
		relayDir bool
		want     bool
	}{
		{"relay attached", true, true},
		{"no relay", false, false},
	}
	for _, tt := range tests {
		for _, mode := range []sqlite.ImportMode{sqlite.ImportModeMerge, sqlite.ImportModeReplace} {
			t.Run(tt.name+"/"+string(mode), func(t *testing.T) {
				initTestApp(t)
				if tt.relayDir {
					setDiagnosticConfig(t, "sync.relay.dir", t.TempDir())
				}
				opts := importOptions(context.Background(), mode, importFlags{})
				require.Equal(t, tt.want, opts.KeepProvisional)
			})
		}
	}
}
