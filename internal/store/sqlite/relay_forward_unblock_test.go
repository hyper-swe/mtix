// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// MTIX-289.1.2.3 (design G1/C1): the gateway-ingest forward rule for relay
// auto-unblocks. White-box: state is seeded through the store, then the
// relay-ingest mirror runs on a hand-built relay event.

type g1Fixture struct {
	s   *Store
	ctx context.Context
	now time.Time
}

// newG1 builds PROJ-1 (X, dependent), PROJ-2 (R) and PROJ-3 (Y), every
// journal row hub-settled ('pushed'), so each test names what is relay-only.
func newG1(t *testing.T) *g1Fixture {
	t.Helper()
	s, err := New(t.TempDir(), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	f := &g1Fixture{s: s, ctx: context.Background(), now: time.Now().UTC().Truncate(time.Second)}
	for i, id := range []string{"PROJ-1", "PROJ-2", "PROJ-3"} {
		n := mkUnblockRoot(id, "PROJ", id, f.now)
		n.Seq = i + 1
		require.NoError(t, s.CreateNode(f.ctx, n))
	}
	return f
}

func (f *g1Fixture) link(t *testing.T, from, to string) {
	t.Helper()
	require.NoError(t, f.s.AddDependency(f.ctx, &model.Dependency{
		FromID: from, ToID: to, DepType: model.DepTypeBlocks, CreatedAt: f.now, CreatedBy: "pm"}))
}

func (f *g1Fixture) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	_, err := f.s.writeDB.ExecContext(f.ctx, q, args...)
	require.NoError(t, err)
}

func (f *g1Fixture) settleAll(t *testing.T) {
	t.Helper()
	f.exec(t, `UPDATE sync_events SET sync_status = 'pushed'`)
}

// relayOnly makes the blocker's create and its link events pending with the
// relay forward marker: what a gateway holds for a relay-only blocker.
func (f *g1Fixture) relayOnly(t *testing.T, blocker string) {
	t.Helper()
	f.exec(t, `UPDATE sync_events SET sync_status = 'pending' WHERE node_id = ? AND op_type IN ('create_node','link_dep')`, blocker)
	f.exec(t, `INSERT INTO relay_forward_pending(event_id)
	           SELECT event_id FROM sync_events WHERE node_id = ? AND op_type IN ('create_node','link_dep')`, blocker)
}

// g1Link is one journaled link_dep event blocker -> x: its id, dep type,
// sync status and lamport clock (the LWW order).
type g1Link struct {
	eventID, depType, status string
	lamport                  int64
}

// relinks replaces every journaled link_dep with the given events, so a test
// controls the LWW order and the settle status of each link for one pair.
func (f *g1Fixture) relinks(t *testing.T, blocker, x string, links ...g1Link) {
	t.Helper()
	f.exec(t, `DELETE FROM sync_events WHERE op_type = 'link_dep'`)
	for _, l := range links {
		payload, err := model.EncodePayload(&model.LinkDepPayload{DependsOnNodeID: x, DepType: l.depType})
		require.NoError(t, err)
		f.exec(t, `INSERT INTO sync_events(event_id, project_prefix, node_id, uid, op_type, payload,
		             wall_clock_ts, lamport_clock, vector_clock, author_id, author_machine_hash, sync_status, created_at)
		           SELECT ?, 'PROJ', id, uid, 'link_dep', ?, ?, ?, '{}', 'peer', 'aaaaaaaaaaaaaaaa', ?, 'x'
		           FROM nodes WHERE id = ?`,
			l.eventID, string(payload), l.lamport, l.lamport, l.status, blocker)
	}
}

func (f *g1Fixture) uid(t *testing.T, id string) string {
	t.Helper()
	var uid string
	require.NoError(t, f.s.readDB.QueryRowContext(f.ctx, `SELECT COALESCE(uid,'') FROM nodes WHERE id = ?`, id).Scan(&uid))
	return uid
}

func (f *g1Fixture) event(t *testing.T, id, evID string, from, to model.Status) *model.SyncEvent {
	t.Helper()
	payload, err := model.EncodePayload(&model.TransitionStatusPayload{From: from, To: to})
	require.NoError(t, err)
	return &model.SyncEvent{
		EventID: evID, ProjectPrefix: "PROJ", NodeID: id, UID: f.uid(t, id), OpType: model.OpTransitionStatus,
		Payload: payload, WallClockTS: 99, LamportClock: 99, VectorClock: model.VectorClock{"peer": 1},
		AuthorID: "peer", AuthorMachineHash: "aaaaaaaaaaaaaaaa",
	}
}

// mirror runs the relay-ingest mirror and returns (sync_status, forward marker).
func (f *g1Fixture) mirror(t *testing.T, e *model.SyncEvent) (string, bool) {
	t.Helper()
	require.NoError(t, f.s.WithTx(f.ctx, func(tx *sql.Tx) error {
		return (syncApplier{clock: time.Now, fromRelay: true}).mirrorIncomingEvent(f.ctx, tx, e)
	}))
	var status string
	require.NoError(t, f.s.readDB.QueryRowContext(f.ctx, `SELECT sync_status FROM sync_events WHERE event_id = ?`, e.EventID).Scan(&status))
	marked, err := f.s.IsRelayForward(f.ctx, e.EventID)
	require.NoError(t, err)
	return status, marked
}

func (f *g1Fixture) requireForwarded(t *testing.T, e *model.SyncEvent) {
	t.Helper()
	status, marked := f.mirror(t, e)
	require.Equal(t, "pending", status)
	require.True(t, marked, "the event must carry the relay forward marker")
}

func (f *g1Fixture) requireWithheld(t *testing.T, e *model.SyncEvent) {
	t.Helper()
	status, marked := f.mirror(t, e)
	require.Equal(t, "applied", status)
	require.False(t, marked, "a relay-only unblock must never be forwarded")
}

// Tests (1) and (2): X's only blocker is relay-only, or its dependency rows
// are gone (after the retire): the relay unblock is mirrored applied, no marker.
func TestRelayUnblock_NoHubPublishedBlocker_NeverForwarded(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, f *g1Fixture)
	}{
		{"no blocker row left", func(*testing.T, *g1Fixture) {}},
		{"only blocker is relay-only", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.relayOnly(t, "PROJ-2")
		}},
		{"hub create but relay-only link", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.exec(t, `UPDATE sync_events SET sync_status = 'pending' WHERE op_type = 'link_dep'`)
		}},
		{"relay-only create but hub link", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.exec(t, `UPDATE sync_events SET sync_status = 'pending' WHERE op_type = 'create_node' AND node_id = 'PROJ-2'`)
		}},
		{"hub link held by a push hold", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.exec(t, `INSERT INTO sync_quarantine(event_id, source, raw_event, reason, first_seen, last_attempt)
			           SELECT event_id, 'push', '{}', 'held', 'x', 'x' FROM sync_events WHERE op_type = 'link_dep'`)
		}},
		{"applied link held by a push hold", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.exec(t, `UPDATE sync_events SET sync_status = 'applied' WHERE op_type = 'link_dep'`)
			f.exec(t, `INSERT INTO sync_quarantine(event_id, source, raw_event, reason, first_seen, last_attempt)
			           SELECT event_id, 'push', '{}', 'held', 'x', 'x' FROM sync_events WHERE op_type = 'link_dep'`)
		}},
		{"applied create held by a push hold", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.exec(t, `UPDATE sync_events SET sync_status = 'applied' WHERE op_type = 'create_node' AND node_id = 'PROJ-2'`)
			f.exec(t, `INSERT INTO sync_quarantine(event_id, source, raw_event, reason, first_seen, last_attempt)
			           SELECT event_id, 'push', '{}', 'held', 'x', 'x' FROM sync_events
			           WHERE op_type = 'create_node' AND node_id = 'PROJ-2'`)
		}},
		{"conflicted create counts as not hub-published", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.exec(t, `UPDATE sync_events SET sync_status = 'conflicted' WHERE op_type = 'create_node' AND node_id = 'PROJ-2'`)
		}},
		{"relink: older link pushed, newer link pending", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.relinks(t, "PROJ-2", "PROJ-1",
				g1Link{"evt-link-old", "blocks", "pushed", 1000},
				g1Link{"evt-link-new", "blocks", "pending", 2000})
		}},
		{"relay-only blocks link beside a later hub-published related link", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.relinks(t, "PROJ-2", "PROJ-1",
				g1Link{"evt-link-blocks", "blocks", "pending", 1000},
				g1Link{"evt-link-related", "related", "pushed", 2000})
		}},
		{"hub-published related dependency is not a blocker", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			require.NoError(t, f.s.AddDependency(f.ctx, &model.Dependency{
				FromID: "PROJ-3", ToID: "PROJ-1", DepType: model.DepTypeRelated, CreatedAt: f.now, CreatedBy: "pm"}))
			f.settleAll(t)
			f.relayOnly(t, "PROJ-2")
		}},
		{"uid-less blocker", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.exec(t, `UPDATE nodes SET uid = NULL WHERE id = 'PROJ-2'`)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newG1(t)
			c.setup(t, f)
			for _, to := range []model.Status{model.StatusOpen, model.StatusInProgress} {
				f.requireWithheld(t, f.event(t, "PROJ-1", "evt-unblock-"+string(to), model.StatusBlocked, to))
			}
		})
	}
}

// Test (3): an X blocked by a hub-published link still forwards, including
// when a relay-only blocker sits beside it, and when no link event is found.
func TestRelayUnblock_HubPublishedBlocker_Forwarded(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, f *g1Fixture)
	}{
		{"hub-published blocker", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
		}},
		{"hub-published beside a relay-only blocker", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.link(t, "PROJ-3", "PROJ-1")
			f.settleAll(t)
			f.relayOnly(t, "PROJ-2")
		}},
		{"hub-pulled applied link and applied create", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.exec(t, `UPDATE sync_events SET sync_status = 'applied' WHERE op_type IN ('link_dep','create_node')`)
		}},
		{"applied link, pushed create", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.exec(t, `UPDATE sync_events SET sync_status = 'applied' WHERE op_type = 'link_dep'`)
		}},
		{"pushed link, applied create", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.exec(t, `UPDATE sync_events SET sync_status = 'applied' WHERE op_type = 'create_node' AND node_id = 'PROJ-2'`)
		}},
		{"relink: older link pending, newer link pushed", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.relinks(t, "PROJ-2", "PROJ-1",
				g1Link{"evt-link-old", "blocks", "pending", 1000},
				g1Link{"evt-link-new", "blocks", "pushed", 2000})
		}},
		{"relink: newer link applied, older link pending, inserted newest first", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.relinks(t, "PROJ-2", "PROJ-1",
				g1Link{"evt-link-new", "blocks", "applied", 2000},
				g1Link{"evt-link-old", "blocks", "pending", 1000})
		}},
		{"hub-published blocks link beside a later relay-only related link", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.relinks(t, "PROJ-2", "PROJ-1",
				g1Link{"evt-link-blocks", "blocks", "pushed", 1000},
				g1Link{"evt-link-related", "related", "pending", 2000})
		}},
		{"no link event for a live dependency row", func(t *testing.T, f *g1Fixture) {
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.exec(t, `DELETE FROM sync_events WHERE op_type = 'link_dep'`)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newG1(t)
			c.setup(t, f)
			f.requireForwarded(t, f.event(t, "PROJ-1", "evt-unblock", model.StatusBlocked, model.StatusOpen))
		})
	}
}

// Test (4, r6 C1): every target other than the auto-unblock shape forwards
// even when X's only blocker is relay-only; so does any other op.
func TestRelayUnblock_OtherTargetsForward(t *testing.T) {
	for _, c := range []struct {
		name     string
		from, to model.Status
	}{
		{"cancel of a blocked task", model.StatusBlocked, model.StatusCancelled},
		{"done from blocked", model.StatusBlocked, model.StatusDone},
		{"invalidated from blocked", model.StatusBlocked, model.StatusInvalidated},
		{"start from open", model.StatusOpen, model.StatusInProgress},
		{"reopen from done", model.StatusDone, model.StatusOpen},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newG1(t)
			f.link(t, "PROJ-2", "PROJ-1")
			f.settleAll(t)
			f.relayOnly(t, "PROJ-2")
			f.requireForwarded(t, f.event(t, "PROJ-1", "evt-other", c.from, c.to))
		})
	}
	t.Run("not a transition", func(t *testing.T) {
		f := newG1(t)
		f.link(t, "PROJ-2", "PROJ-1")
		f.settleAll(t)
		f.relayOnly(t, "PROJ-2")
		e := f.event(t, "PROJ-1", "evt-comment", model.StatusBlocked, model.StatusOpen)
		e.OpType = model.OpUpdateField
		f.requireForwarded(t, e)
	})
}

// Test (5, r6 C1): the Y chain. Y is blocked only by relay-only R and blocks
// the hub-visible X through a hub-published Y->X link. The relay cancel of Y
// forwards, and the unblock of X it causes forwards too (Y is hub-published).
func TestRelayUnblock_YChain_HubXUnblocks(t *testing.T) {
	f := newG1(t)
	f.link(t, "PROJ-2", "PROJ-3") // R blocks Y
	f.link(t, "PROJ-3", "PROJ-1") // Y blocks X
	f.settleAll(t)
	f.exec(t, `UPDATE sync_events SET sync_status = 'pending' WHERE op_type = 'link_dep' AND node_id = 'PROJ-2'`)
	f.exec(t, `UPDATE sync_events SET sync_status = 'pending' WHERE op_type = 'create_node' AND node_id = 'PROJ-2'`)
	f.exec(t, `INSERT INTO relay_forward_pending(event_id) SELECT event_id FROM sync_events WHERE sync_status = 'pending'`)

	f.requireForwarded(t, f.event(t, "PROJ-3", "evt-cancel-y", model.StatusBlocked, model.StatusCancelled))
	f.requireForwarded(t, f.event(t, "PROJ-1", "evt-unblock-x", model.StatusBlocked, model.StatusOpen))
	// Y itself, blocked only by relay-only R, withholds its own auto-unblock.
	f.requireWithheld(t, f.event(t, "PROJ-3", "evt-unblock-y", model.StatusBlocked, model.StatusOpen))
}

// Test (1) end to end: the relay unblock goes through ApplyRelayEvent and is
// not queued for the hub push.
func TestRelayUnblock_ApplyRelayEvent_NotPushed(t *testing.T) {
	f := newG1(t)
	f.link(t, "PROJ-2", "PROJ-1")
	f.settleAll(t)
	f.relayOnly(t, "PROJ-2")
	e := f.event(t, "PROJ-1", "evt-unblock-e2e", model.StatusBlocked, model.StatusOpen)
	require.NoError(t, f.s.WithTx(f.ctx, func(tx *sql.Tx) error { return f.s.ApplyRelayEvent(f.ctx, tx, e) }))
	pending, err := f.s.ReadPendingEvents(f.ctx, 100)
	require.NoError(t, err)
	for _, p := range pending {
		require.NotEqual(t, "evt-unblock-e2e", p.EventID)
	}
	marked, err := f.s.IsRelayForward(f.ctx, "evt-unblock-e2e")
	require.NoError(t, err)
	require.False(t, marked)
}

// An unreadable transition payload is a wrapped error, never a silent
// (false, nil) decision.
func TestRelayUnblock_UnreadablePayload_ReturnsWrappedError(t *testing.T) {
	f := newG1(t)
	e := f.event(t, "PROJ-1", "evt-bad-payload", model.StatusBlocked, model.StatusOpen)
	e.Payload = []byte("not json")
	err := f.s.WithTx(f.ctx, func(tx *sql.Tx) error {
		never, err := relayUnblockNeverForwards(f.ctx, tx, e)
		require.False(t, never)
		return err
	})
	require.Error(t, err)
	var syntaxErr *json.SyntaxError
	require.ErrorAs(t, err, &syntaxErr)
	require.Contains(t, err.Error(), "decode transition payload")
}

// Rule 1b: the two lookups are index-served, not a table scan.
func TestRelayUnblock_Queries_Plan_IndexServed(t *testing.T) {
	deps := annotationWinnerPlan(t, relayBlockersSQL, "PROJ-1", "blocks")
	require.Contains(t, deps, "idx_deps_to")
	require.NotContains(t, deps, "SCAN d")
	link := annotationWinnerPlan(t, relayLinkLookupSQL, "uid-1", "PROJ-1", "blocks")
	require.Contains(t, link, "idx_sync_events_uid")
	require.NotContains(t, link, "SCAN sync_events")
}
