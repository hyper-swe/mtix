// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/relay/publisher"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// Held relay events in the doctor check of tasks peers do not hold
// (MTIX-112.17.16.37.2, design r3 sections 4 and 7 story 4): relay publishing
// holds the events of a task with no logged creation, so the check that names
// such tasks for push names them for relay too, with the same fix, and a
// foreign-authored task gets text that does not tell the agent to re-create it.

// relayPublishOnce publishes the current store's journal to a fresh relay
// directory, as one relay tick would.
func relayPublishOnce(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	p, err := publisher.New(publisher.Config{
		Journal: app.store, SegmentsDir: dir, PeerID: "0123456789abcdef",
		Key: []byte("fr21-publisher-fixed-test-key-32b"), KeyEpoch: 1,
	})
	require.NoError(t, err)
	_, err = p.PublishPending(context.Background())
	require.NoError(t, err)
}

// relayOnlyUnloggedTask sets up TEST-1 (logged) and TEST-2 (no logged
// creation), edits TEST-2, and returns once relay has published. No hub is
// configured: only relay holds exist.
func relayOnlyUnloggedTask(t *testing.T, foreign bool) {
	t.Helper()
	t.Setenv(sqlite.AuthorIDEnv, "agent-a")
	initTestApp(t)
	require.NoError(t, runCreate("logged", "", "", 3, "", "", "", "", ""))
	require.NoError(t, runCreate("imported", "", "", 3, "", "", "", "", ""))
	unlogTask(t, "TEST-2")
	require.NoError(t, runUpdate("TEST-2", "retitled", "", "", "", 0, "", ""))
	if foreign {
		_, err := app.store.WriteDB().ExecContext(context.Background(),
			`UPDATE sync_events SET author_id = 'agent-f', author_machine_hash = '00ff00ff00ff00ff'
			 WHERE node_id = 'TEST-2' AND op_type <> 'create_node'`)
		require.NoError(t, err)
	}
	relayPublishOnce(t)
}

// TestDoctorUnloggedCheck_RelayOnlyOwedRows_FailsWithRecreateFix is design r3
// T1 (doctor half): with relay as the only transport, the check fails while
// relay holds an edit of TEST-2, names the task and gives the same re-create
// fix as push; --json carries the same name, detail and fix.
func TestDoctorUnloggedCheck_RelayOnlyOwedRows_FailsWithRecreateFix(t *testing.T) {
	relayOnlyUnloggedTask(t, false)
	c := checkUnloggedHolds(context.Background(), app.store)
	require.False(t, c.Pass, "relay holds an edit of a task the journal has no creation for: %s", c.Detail)
	require.Contains(t, c.Detail, "TEST-2")
	require.Contains(t, c.Fix, `mtix create "<its title>"`)
	require.Contains(t, c.Fix, "mtix delete TEST-2 --cascade")

	raw, err := json.Marshal(c)
	require.NoError(t, err)
	var back DoctorCheck
	require.NoError(t, json.Unmarshal(raw, &back))
	require.Equal(t, c, back, "the JSON report carries the same name, detail and fix")
}

// TestDoctorUnloggedCheck_RelayOwedForeignAuthor_NamesAuthorCreationNotReached
// is design r3 T6 (text half): a held relay event authored on another machine
// is about a task whose creation lives there. Re-creating it would duplicate a
// live task, so the check says the creation has not reached this store, that
// it is released when it arrives, and not to re-create it.
func TestDoctorUnloggedCheck_RelayOwedForeignAuthor_NamesAuthorCreationNotReached(t *testing.T) {
	relayOnlyUnloggedTask(t, true)
	c := checkUnloggedHolds(context.Background(), app.store)
	require.False(t, c.Pass, c.Detail)
	require.Contains(t, c.Detail, "TEST-2")
	text := "the author's creation has not reached this store; it is released when it arrives " +
		"(relay clone or pull); do not re-create"
	require.Contains(t, c.Detail+" "+c.Fix, text)
	require.NotContains(t, c.Fix, "mtix create", "a foreign task is never re-created here")
}
