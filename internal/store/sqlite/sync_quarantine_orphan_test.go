// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// Which pulled events wait for a task missing here (MTIX-112.17.16.54). The
// store holds TEST-1, TEST-2 (soft-deleted) and TEST-1.1. TEST-8 and below are
// missing. The checks before the apply are the caller's (admit).

const (
	orphanEventID  = "0193fb00-0000-7000-8000-0000000000e1"
	orphanCreateID = "0193fb00-0000-7000-8000-0000000000c1"
	orphanOuterID  = "0193fb00-0000-7000-8000-0000000000c2"
	missingTaskUID = "0193fb00-0000-7000-8000-0000000000f1"
)

// orphanRow is the quarantine row of a pulled event, with a stored reason that
// says nothing about a missing task.
func orphanRow(t *testing.T, id string, op model.OpType, node, uid, payload string) sqlite.QuarantinedEvent {
	t.Helper()
	raw, err := json.Marshal(&model.SyncEvent{
		EventID: id, ProjectPrefix: "TEST", NodeID: node, UID: uid, OpType: op, Payload: json.RawMessage(payload),
		LamportClock: 5, VectorClock: model.VectorClock{}, AuthorID: "peer", AuthorMachineHash: "0123456789abcdef",
	})
	require.NoError(t, err)
	return sqlite.QuarantinedEvent{EventID: id, Source: "pull", RawEvent: string(raw), Reason: "first reason",
		FirstSeen: "2026-09-25T10:00:00Z", LastAttempt: "2026-09-25T10:00:00Z"}
}

// orphanStore returns the store of the table and the uid of TEST-1.
func orphanStore(t *testing.T) (*sqlite.Store, string) {
	t.Helper()
	ctx := context.Background()
	s := newTestStore(t)
	at := time.Date(2026, 9, 25, 10, 0, 0, 0, time.UTC)
	require.NoError(t, s.CreateNode(ctx, makeRootNode("TEST-1", "TEST", "here", at)))
	require.NoError(t, s.CreateNode(ctx, makeChildNode("TEST-1.1", "TEST-1", "TEST", "child", 1, 1, at)))
	deleted := makeRootNode("TEST-2", "TEST", "deleted", at)
	deleted.Seq = 2
	require.NoError(t, s.CreateNode(ctx, deleted))
	require.NoError(t, s.DeleteNode(ctx, "TEST-2", false, "test"))
	// The hub granted these numbers: none of the creations is pending.
	_, err := s.WriteDB().ExecContext(ctx, `UPDATE sync_events SET sync_status = 'applied'`)
	require.NoError(t, err)
	var uid string
	require.NoError(t, s.QueryRow(ctx, `SELECT uid FROM nodes WHERE id = 'TEST-1'`).Scan(&uid))
	return s, uid
}

func admitAll(*model.SyncEvent, int64) error { return nil }

func TestQuarantinedPullOrphan_ByWhatTheStoreHolds(t *testing.T) {
	const edit = `{"field_name":"title","new_value":"new"}`
	tests := []struct {
		name          string
		op            model.OpType
		node, payload string
		uid           string // "TEST-1" stands for its uid
		want          bool
	}{
		{"edit, task missing", model.OpUpdateField, "TEST-8", edit, missingTaskUID, true},
		{"edit without uid, task missing", model.OpUpdateField, "TEST-8", edit, "", true},
		{"edit, task here", model.OpUpdateField, "TEST-1", edit, "TEST-1", false},
		{"edit, task here under another number", model.OpUpdateField, "TEST-8", edit, "TEST-1", false},
		{"edit, number held by another task", model.OpUpdateField, "TEST-1", edit, missingTaskUID, true},
		{"edit, task deleted here", model.OpUpdateField, "TEST-2", edit, "", false},
		{"description edit without a value, task missing", model.OpUpdateField, "TEST-8", `{"field_name":"description"}`, missingTaskUID, true},
		{"labels edit, task missing", model.OpUpdateField, "TEST-8", `{"field_name":"labels","new_value":["a"]}`, missingTaskUID, true},
		{"claim, task missing", model.OpClaim, "TEST-8", `{"agent_id":"peer"}`, missingTaskUID, true},
		{"prompt, task missing", model.OpSetPrompt, "TEST-8", `{"prompt_text":"p"}`, missingTaskUID, true},
		{"acceptance, task missing", model.OpSetAcceptance, "TEST-8", `{"acceptance_text":"a"}`, missingTaskUID, true},
		{"comment, task missing", model.OpComment, "TEST-8", `{"author_id":"peer","body":"b"}`, missingTaskUID, true},
		{"creation, parent missing", model.OpCreateNode, "TEST-8.1", `{"title":"c","parent_id":"TEST-8"}`, "", true},
		{"creation, parent here", model.OpCreateNode, "TEST-1.2", `{"title":"c","parent_id":"TEST-1"}`, "", false},
		{"creation of a root", model.OpCreateNode, "TEST-8", `{"title":"c"}`, "", false},
		{"link, target missing", model.OpLinkDep, "TEST-1", `{"depends_on_node_id":"TEST-8","dep_type":"blocks"}`, "TEST-1", true},
		{"link, source missing", model.OpLinkDep, "TEST-8", `{"depends_on_node_id":"TEST-1","dep_type":"blocks"}`, missingTaskUID, true},
		{"link, both here", model.OpLinkDep, "TEST-1", `{"depends_on_node_id":"TEST-1.1","dep_type":"blocks"}`, "TEST-1", false},
		{"unlink, both missing", model.OpUnlinkDep, "TEST-8", `{"depends_on_node_id":"TEST-9","dep_type":"blocks"}`, missingTaskUID, false},
		{"delete, task missing", model.OpDelete, "TEST-8", `{}`, missingTaskUID, false},

		// Refused for another reason: the missing task changes nothing.
		{"edit with a bad value, task missing", model.OpUpdateField, "TEST-8", `{"field_name":"priority","new_value":"high"}`, missingTaskUID, false},
		{"edit with a bad issue type, task missing", model.OpUpdateField, "TEST-8", `{"field_name":"issue_type","new_value":7}`, missingTaskUID, false},
		{"title edit without a value, task missing", model.OpUpdateField, "TEST-8", `{"field_name":"title"}`, missingTaskUID, false},
		{"labels edit with a number, task missing", model.OpUpdateField, "TEST-8", `{"field_name":"labels","new_value":7}`, missingTaskUID, false},
		{"labels edit with a list of numbers, task missing", model.OpUpdateField, "TEST-8", `{"field_name":"labels","new_value":[7]}`, missingTaskUID, false},
		{"edit of an unknown field, task missing", model.OpUpdateField, "TEST-8", `{"field_name":"uid","new_value":"x"}`, missingTaskUID, false},
		{"comment without identity, task missing", model.OpComment, "TEST-8", `{"author_id":"peer","body":"b","annotation":{"id":""}}`, missingTaskUID, false},
		{"creation with a bad payload, parent missing", model.OpCreateNode, "TEST-8.1", `{"title":7,"parent_id":"TEST-8"}`, "", false},
		{"creation with a held uid, parent missing", model.OpCreateNode, "TEST-8.1", `{"title":"c","parent_id":"TEST-8"}`, "TEST-1", false},
		{"link with a bad type, target missing", model.OpLinkDep, "TEST-1", `{"depends_on_node_id":"TEST-8","dep_type":7}`, "TEST-1", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, held := orphanStore(t)
			if tt.uid == "TEST-1" {
				tt.uid = held
			}
			q := orphanRow(t, orphanEventID, tt.op, tt.node, tt.uid, tt.payload)

			got, err := s.QuarantinedPullOrphan(context.Background(), q, admitAll)

			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

// TestQuarantinedPullOrphan_PendingNumber_IsNoOrphan: the event names a number
// a local task holds whose creation the hub does not have yet: the source of a
// link, or a creation's own number when its parent_id is not the task above it.
// That refuses the event, and the other, missing task changes nothing.
func TestQuarantinedPullOrphan_PendingNumber_IsNoOrphan(t *testing.T) {
	tests := []struct {
		name    string
		op      model.OpType
		payload string
	}{
		{"source of a link", model.OpLinkDep, `{"depends_on_node_id":"TEST-8","dep_type":"blocks"}`},
		{"own number of a creation", model.OpCreateNode, `{"title":"c","parent_id":"TEST-8"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestStore(t)
			ctx := context.Background()
			require.NoError(t, s.CreateNode(ctx, makeRootNode("TEST-1", "TEST", "pending", time.Date(2026, 9, 25, 10, 0, 0, 0, time.UTC))))
			q := orphanRow(t, orphanEventID, tt.op, "TEST-1", "", tt.payload)

			got, err := s.QuarantinedPullOrphan(ctx, q, admitAll)

			require.NoError(t, err)
			require.False(t, got)
		})
	}
}

// TestQuarantinedPullOrphan_BehindACreation_JudgedByThatCreation: an event that
// waits behind a quarantined creation is an orphan when that creation is one,
// through every creation in between, and never when a creation is refused for
// another reason. A delete behind an orphan is one too: it waits, not applies.
func TestQuarantinedPullOrphan_BehindACreation_JudgedByThatCreation(t *testing.T) {
	const child = `{"title":"c","parent_id":"TEST-8"}`
	tests := []struct {
		name    string
		op      model.OpType
		payload string
		outer   string // payload of the creation of TEST-8, "" for none
		refuse  string // event id admit refuses
		want    bool
	}{
		{"edit behind an orphan", model.OpUpdateField, `{"field_name":"title","new_value":"n"}`, "", "", true},
		{"delete behind an orphan", model.OpDelete, `{}`, "", "", true},
		{"edit with a bad value behind an orphan", model.OpUpdateField, `{"field_name":"title","new_value":7}`, "", "", false},
		{"creation refused before the apply", model.OpDelete, `{}`, "", orphanCreateID, false},
		{"second creation has a bad payload", model.OpDelete, `{}`, `{"title":7}`, "", false},
		{"second creation refused before the apply", model.OpDelete, `{}`, `{"title":"o"}`, orphanOuterID, false},
		{"second creation needs nothing", model.OpDelete, `{}`, `{"title":"o"}`, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := orphanStore(t)
			ctx := context.Background()
			rows := []sqlite.QuarantinedEvent{orphanRow(t, orphanCreateID, model.OpCreateNode, "TEST-8.1", orphanCreateID, child)}
			if tt.outer != "" {
				rows = append(rows, orphanRow(t, orphanOuterID, model.OpCreateNode, "TEST-8", orphanOuterID, tt.outer))
			}
			quarantineRows(t, s, rows...)
			q := orphanRow(t, orphanEventID, tt.op, "TEST-8.1", orphanCreateID, tt.payload)

			got, err := s.QuarantinedPullOrphan(ctx, q, func(e *model.SyncEvent, _ int64) error {
				if e.EventID == tt.refuse {
					return model.ErrInvalidInput
				}
				return nil
			})

			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

// TestQuarantinedPullOrphan_BehindSeveralCreations_EachMustBeAnOrphan: an event
// can wait behind more than one quarantined creation: the line of parents, or
// the two ends of a link. One that another cause refuses keeps the event out,
// whichever creation has the lower event id. A creation reached twice is no
// refusal; two creations that wait for each other are.
func TestQuarantinedPullOrphan_BehindSeveralCreations_EachMustBeAnOrphan(t *testing.T) {
	type creation struct{ node, uid, payload string }
	const (
		newChild = `{"title":"e","parent_id":"TEST-8.1.1"}`
		link     = `{"depends_on_node_id":"TEST-9.1","dep_type":"blocks"}`
	)
	upper := creation{"TEST-8.1", "", `{"title":"a","parent_id":"TEST-8"}`}
	tests := []struct {
		name          string
		op            model.OpType
		node, payload string
		other         creation // uid "TEST-1" stands for its uid
		want          bool
	}{
		{"creation, both are orphans", model.OpCreateNode, "TEST-8.1.1.1", newChild,
			creation{"TEST-8.1.1", "", `{"title":"b","parent_id":"TEST-8.1"}`}, true},
		{"creation, the nearer has a held uid", model.OpCreateNode, "TEST-8.1.1.1", newChild,
			creation{"TEST-8.1.1", "TEST-1", `{"title":"b","parent_id":"TEST-8.1"}`}, false},
		{"creation, the nearer has a bad payload", model.OpCreateNode, "TEST-8.1.1.1", newChild,
			creation{"TEST-8.1.1", "", `{"title":7,"parent_id":"TEST-8.1"}`}, false},
		{"edit without uid, the nearer has a held uid", model.OpUpdateField, "TEST-8.1.1", `{"field_name":"title","new_value":"n"}`,
			creation{"TEST-8.1.1", "TEST-1", `{"title":"b","parent_id":"TEST-8.1"}`}, false},
		{"link, both ends behind orphans", model.OpLinkDep, "TEST-8.1", link,
			creation{"TEST-9.1", "", `{"title":"b","parent_id":"TEST-9"}`}, true},
		{"link, the target's has a held uid", model.OpLinkDep, "TEST-8.1", link,
			creation{"TEST-9.1", "TEST-1", `{"title":"b","parent_id":"TEST-9"}`}, false},
	}
	for _, tt := range tests {
		for order, ids := range map[string][2]string{
			"orphan first": {orphanCreateID, orphanOuterID}, "orphan last": {orphanOuterID, orphanCreateID},
		} {
			t.Run(tt.name+", "+order, func(t *testing.T) {
				s, held := orphanStore(t)
				other := tt.other
				if other.uid == "TEST-1" {
					other.uid = held
				}
				quarantineRows(t, s, orphanRow(t, ids[0], model.OpCreateNode, upper.node, upper.uid, upper.payload),
					orphanRow(t, ids[1], model.OpCreateNode, other.node, other.uid, other.payload))

				got, err := s.QuarantinedPullOrphan(context.Background(), orphanRow(t, orphanEventID, tt.op, tt.node, "", tt.payload), admitAll)

				require.NoError(t, err)
				require.Equal(t, tt.want, got)
			})
		}
	}

	t.Run("two creations with one uid wait for each other", func(t *testing.T) {
		s, _ := orphanStore(t)
		quarantineRows(t, s, orphanRow(t, orphanCreateID, model.OpCreateNode, "TEST-8.1", missingTaskUID, upper.payload),
			orphanRow(t, orphanOuterID, model.OpCreateNode, "TEST-9.1", missingTaskUID, `{"title":"b","parent_id":"TEST-9"}`))

		got, err := s.QuarantinedPullOrphan(context.Background(), orphanRow(t, orphanEventID, model.OpDelete, "TEST-8.1", missingTaskUID, `{}`), admitAll)

		require.NoError(t, err)
		require.False(t, got)
	})
}

// quarantineRows stores rows in the quarantine.
func quarantineRows(t *testing.T, s *sqlite.Store, rows ...sqlite.QuarantinedEvent) {
	t.Helper()
	quarantineTx(t, s, func(tx *sql.Tx) error {
		for _, q := range rows {
			if err := sqlite.QuarantineEvent(context.Background(), tx, q); err != nil {
				return err
			}
		}
		return nil
	})
}

// TestQuarantinedPullOrphan_SourceRawAndAdmission: a held push event, a raw
// event that does not decode and an event admit refuses are no orphans. admit
// gets the local Lamport clock. A failed read is an error, never an answer.
func TestQuarantinedPullOrphan_SourceRawAndAdmission(t *testing.T) {
	s, _ := orphanStore(t)
	ctx := context.Background()
	row := orphanRow(t, orphanEventID, model.OpDefer, "TEST-8", missingTaskUID, `{}`)
	want, err := s.LocalLamportClock(ctx)
	require.NoError(t, err)
	require.Positive(t, want)
	var got int64

	orphan, err := s.QuarantinedPullOrphan(ctx, row, func(_ *model.SyncEvent, local int64) error { got = local; return nil })
	require.NoError(t, err)
	require.True(t, orphan)
	require.Equal(t, want, got)

	orphan, err = s.QuarantinedPullOrphan(ctx, row, func(*model.SyncEvent, int64) error { return errors.New("refused") })
	require.NoError(t, err)
	require.False(t, orphan)

	push, bad := row, row
	push.Source, bad.RawEvent = sqlite.QuarantineSourcePush, "not-json"
	for _, q := range []sqlite.QuarantinedEvent{push, bad} {
		orphan, err = s.QuarantinedPullOrphan(ctx, q, admitAll)
		require.NoError(t, err)
		require.False(t, orphan)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = s.QuarantinedPullOrphan(cancelled, row, admitAll)
	require.ErrorIs(t, err, context.Canceled)
}
