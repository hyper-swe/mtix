// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"database/sql"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/relay/lifecycle"
	"github.com/hyper-swe/mtix/internal/relay/metadata"
	"github.com/hyper-swe/mtix/internal/relay/tick"
	"github.com/hyper-swe/mtix/internal/store"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/hyper-swe/mtix/internal/testutil"
	"github.com/stretchr/testify/require"
)

func gatewayStore(t *testing.T, now func() time.Time) *sqlite.Store {
	t.Helper()
	s := testutil.NewTestStore(t).(*sqlite.Store)
	s.SetClock(now)
	return s
}

func gatewayNode(t *testing.T, s *sqlite.Store, id string, seq int) *model.SyncEvent {
	t.Helper()
	n := testutil.MakeNode(t, testutil.WithTitle(id))
	n.ID, n.Seq = id, seq
	require.NoError(t, s.CreateNode(t.Context(), n))
	events, err := s.ReadPendingEvents(t.Context(), 10)
	require.NoError(t, err)
	require.Len(t, events, 1)
	return events[0]
}

func gatewayTick(t *testing.T, cfg tick.StackConfig) tick.Result {
	t.Helper()
	stack, err := tick.Open(cfg)
	require.NoError(t, err)
	result, err := stack.Pass(t.Context())
	require.NoError(t, err)
	require.Empty(t, result.Ingest.Stalls)
	require.Zero(t, result.Ingest.Quarantined)
	return result
}

func hubApply(t *testing.T, s *sqlite.Store, event *model.SyncEvent) {
	t.Helper()
	require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
		return s.IdempotentApply(t.Context(), tx, event)
	}))
}

func requireGatewayEvents(t *testing.T, s *sqlite.Store, want ...string) {
	t.Helper()
	rows, err := s.ReadRelayJournalSince(t.Context(), 0, 10)
	require.NoError(t, err)
	var ids []string
	for _, row := range rows {
		ids = append(ids, row.Event.EventID)
	}
	require.ElementsMatch(t, want, ids)
}

// TestRelayGate_HybridGateway_ForwardsBothWaysAndAppliesDuplicateOnce exercises
// the hub push queue and the shared-directory tick (FR-21 §11.7, MTIX-64.9.2).
func TestRelayGate_HybridGateway_ForwardsBothWaysAndAppliesDuplicateOnce(t *testing.T) {
	now := testutil.FixedClock(time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC))
	hub, gateway, peer := gatewayStore(t, now), gatewayStore(t, now), gatewayStore(t, now)
	g := tick.StackConfig{Store: gateway, PeerID: "0123456789abcdef", RelayDir: t.TempDir(), Now: now}
	p := tick.StackConfig{Store: peer, PeerID: "fedcba9876543210", RelayDir: g.RelayDir, Now: now}
	_, err := lifecycle.Init(lifecycle.InitRequest{
		RelayDir: g.RelayDir, RelayID: "01a0238b-d7d5-77cc-95c6-98a472ed7803",
		CreatedAt: now(), CreatedBy: g.PeerID,
		Projects: []metadata.Project{{Prefix: "TEST", FirstEventHash: "aaaa"}},
	})
	require.NoError(t, err)
	fromHub := gatewayNode(t, hub, "TEST-1", 1)
	fromPeer := gatewayNode(t, peer, "TEST-2", 2)
	hubApply(t, gateway, fromHub)
	gatewayTick(t, g)
	gatewayTick(t, p)
	requireGatewayEvents(t, peer, fromHub.EventID, fromPeer.EventID)
	// The peer republishes its journal, including the original hub event.
	gatewayTick(t, p)
	pass := gatewayTick(t, g)
	require.Equal(t, 2, pass.Ingest.Applied)
	requireGatewayEvents(t, gateway, fromHub.EventID, fromPeer.EventID)
	// "Applies duplicate once": the hub event reached the gateway twice (hub, then
	// relay) and the peer's event once, and each is recorded exactly once.
	for _, id := range []string{fromHub.EventID, fromPeer.EventID} {
		require.Equal(t, 1, countRows(t, gateway, "applied_events", id), "applied once: %s", id)
		require.Equal(t, 1, countRows(t, gateway, "sync_events", id), "journaled once: %s", id)
	}
	require.Zero(t, countRows(t, gateway, "relay_forward_pending", fromHub.EventID),
		"the hub's own event is never queued to be forwarded back to the hub")

	// Drain the same projection used by sync push into the offline hub.
	outgoing, err := gateway.ReadPendingEvents(t.Context(), 10)
	require.NoError(t, err)
	for _, event := range outgoing {
		hubApply(t, hub, event)
	}
	requireGatewayEvents(t, hub, fromHub.EventID, fromPeer.EventID)
}

// twoRelayPeers initialises a relay directory and returns the stack
// configuration of a peer that publishes and of a peer that reads.
func twoRelayPeers(t *testing.T, now func() time.Time) (writer, reader tick.StackConfig) {
	t.Helper()
	writer = tick.StackConfig{Store: gatewayStore(t, now), PeerID: "0123456789abcdef", RelayDir: t.TempDir(), Now: now}
	reader = tick.StackConfig{Store: gatewayStore(t, now), PeerID: "fedcba9876543210", RelayDir: writer.RelayDir, Now: now}
	_, err := lifecycle.Init(lifecycle.InitRequest{
		RelayDir: writer.RelayDir, RelayID: "01a0238b-d7d5-77cc-95c6-98a472ed7803",
		CreatedAt: now(), CreatedBy: writer.PeerID,
		Projects: []metadata.Project{{Prefix: "TEST", FirstEventHash: "aaaa"}},
	})
	require.NoError(t, err)
	return writer, reader
}

// relayPass runs one publish-then-ingest pass and returns its result; unlike
// gatewayTick it asserts nothing about the ingest, so a test can say what it
// expects.
func relayPass(t *testing.T, cfg tick.StackConfig) tick.Result {
	t.Helper()
	stack, err := tick.Open(cfg)
	require.NoError(t, err)
	result, err := stack.Pass(t.Context())
	require.NoError(t, err)
	return result
}

// unlogGatewayTask removes the creation of task id from the journal, the
// state a merge import made before the store first synced leaves.
func unlogGatewayTask(t *testing.T, s *sqlite.Store, id string) {
	t.Helper()
	res, err := s.WriteDB().ExecContext(t.Context(), `
		DELETE FROM sync_events WHERE op_type = 'create_node'
		  AND uid = (SELECT uid FROM nodes WHERE id = ?)`, id)
	require.NoError(t, err)
	n, err := res.RowsAffected()
	require.NoError(t, err)
	require.Equal(t, int64(1), n, "the creation of %s was in the journal", id)
}

// gatewayTask creates task id without asserting how many events are pending.
func gatewayTask(t *testing.T, s *sqlite.Store, id string, seq int) {
	t.Helper()
	n := testutil.MakeNode(t, testutil.WithTitle(id))
	n.ID, n.Seq = id, seq
	require.NoError(t, s.CreateNode(t.Context(), n))
}

func retitle(t *testing.T, s *sqlite.Store, id, title string) {
	t.Helper()
	require.NoError(t, s.UpdateNode(t.Context(), id, &store.NodeUpdate{Title: &title}))
}

// TestRelayTwoPeers_UnloggedTaskEdits_PeerQuarantinesNothing is design r3 T1,
// the ticket's repro (MTIX-112.17.16.37.2): peer A has TEST-2 on its board with
// no logged creation and edits it. Relay used to publish the edit; peer B,
// which never received the task, quarantined it. A edit of the logged TEST-1
// in the same pass still reaches B.
func TestRelayTwoPeers_UnloggedTaskEdits_PeerQuarantinesNothing(t *testing.T) {
	now := testutil.FixedClock(time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC))
	a, b := twoRelayPeers(t, now)
	logged := gatewayNode(t, a.Store.(*sqlite.Store), "TEST-1", 1)
	gatewayTask(t, a.Store.(*sqlite.Store), "TEST-2", 2)
	unlogGatewayTask(t, a.Store.(*sqlite.Store), "TEST-2")
	retitle(t, a.Store.(*sqlite.Store), "TEST-2", "edited without a logged creation")
	retitle(t, a.Store.(*sqlite.Store), "TEST-1", "edited with a logged creation")

	relayPass(t, a)
	pass := relayPass(t, b)
	require.Zero(t, pass.Ingest.Quarantined, "peer B quarantines the edit of a task it never received")
	require.Empty(t, pass.Ingest.Stalls, "peer B stalls on the edit of a task it never received")

	peer := b.Store.(*sqlite.Store)
	n, err := peer.GetNode(t.Context(), "TEST-1")
	require.NoError(t, err)
	require.Equal(t, "edited with a logged creation", n.Title, "the logged task's edit arrives")
	_, err = peer.GetNode(t.Context(), "TEST-2")
	require.Error(t, err, "peer B never holds the task with no logged creation")
	rows, err := peer.ReadRelayJournalSince(t.Context(), 0, 50)
	require.NoError(t, err)
	for _, row := range rows {
		require.NotEqual(t, "TEST-2", row.Event.NodeID, "no event of TEST-2 reaches B: %s", row.Event.EventID)
	}
	require.Contains(t, journalIDs(t, peer), logged.EventID)
}

func journalIDs(t *testing.T, s *sqlite.Store) []string {
	t.Helper()
	rows, err := s.ReadRelayJournalSince(t.Context(), 0, 50)
	require.NoError(t, err)
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.Event.EventID)
	}
	return ids
}

// TestGateway_RelayIngestedForeignUnloggedSubject_HeldWithForeignAuthorText is
// design r3 T6 (publish half; MTIX-289 gateway case): the gateway's journal
// holds an edit authored on another machine of a task the gateway has no
// logged creation for. The rule does not depend on who wrote the row, so the
// gateway holds it too and the peer behind it quarantines nothing. (The row is
// written into the journal directly: a relay ingest of a foreign edit of a
// task with no creation is quarantined at the gateway itself, so this is the
// shape of a row that reached the journal some other way.) The doctor text for
// such a row is TestDoctorUnloggedCheck_RelayOwedForeignAuthor_NamesAuthorCreationNotReached.
func TestGateway_RelayIngestedForeignUnloggedSubject_HeldWithForeignAuthorText(t *testing.T) {
	now := testutil.FixedClock(time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC))
	gateway, peer := twoRelayPeers(t, now)
	g := gateway.Store.(*sqlite.Store)
	gatewayNode(t, g, "TEST-1", 1)
	gatewayTask(t, g, "TEST-2", 2)
	unlogGatewayTask(t, g, "TEST-2")
	retitle(t, g, "TEST-2", "edited by another machine")
	_, err := g.WriteDB().ExecContext(t.Context(), `UPDATE sync_events
		SET author_id = 'agent-f', author_machine_hash = '00ff00ff00ff00ff'
		WHERE node_id = 'TEST-2' AND op_type <> 'create_node'`)
	require.NoError(t, err)

	relayPass(t, gateway)
	pass := relayPass(t, peer)
	require.Zero(t, pass.Ingest.Quarantined, "the peer behind the gateway quarantines nothing")
	require.Empty(t, pass.Ingest.Stalls, "the peer behind the gateway stalls on the edit")
	for _, row := range mustJournal(t, peer.Store.(*sqlite.Store)) {
		require.NotEqual(t, "TEST-2", row.Event.NodeID, "no event of TEST-2 passes the gateway: %s", row.Event.EventID)
	}
}

func mustJournal(t *testing.T, s *sqlite.Store) []sqlite.RelayJournalEvent {
	t.Helper()
	rows, err := s.ReadRelayJournalSince(t.Context(), 0, 50)
	require.NoError(t, err)
	return rows
}
