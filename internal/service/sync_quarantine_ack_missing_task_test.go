// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/hyper-swe/mtix/internal/sync/validator"
)

// createAckTasks creates root tasks with these numbers in st.
func createAckTasks(t *testing.T, st *sqlite.Store, ids ...string) {
	t.Helper()
	for i, id := range ids {
		node := makeRootForSettle(st, id, "TEST", time.Date(2026, 3, 14, 9, 0, 0, 0, time.UTC))
		node.Seq = i + 1
		require.NoError(t, st.CreateNode(t.Context(), node))
	}
}

// ackRaw is a retained event of a task, TEST-9, that no test creates.
func ackRaw(t *testing.T, op model.OpType, node, uid string, lamport int64, payload string) string {
	t.Helper()
	raw, err := json.Marshal(&model.SyncEvent{
		EventID: quarantineAckEventID, ProjectPrefix: "TEST", NodeID: node, UID: uid, OpType: op,
		Payload: json.RawMessage(payload), LamportClock: lamport, VectorClock: model.VectorClock{},
		AuthorID: "peer", AuthorMachineHash: "0123456789abcdef",
	})
	require.NoError(t, err)
	return string(raw)
}

// TestSyncServiceAcknowledgeQuarantine_MissingTask_OnlyCause: a pulled event
// whose task is missing here can be acknowledged (MTIX-112.17.16.54). One that
// anything else refuses too cannot, although its task is missing as well: a bad
// payload, a held uid, a clock over the bound. The stored reason is that of the
// first failure, so it neither grants nor refuses. The doctor's rule agrees.
func TestSyncServiceAcknowledgeQuarantine_MissingTask_OnlyCause(t *testing.T) {
	const edit = `{"field_name":"title","new_value":"new"}`
	const child = `{"title":"c","parent_id":"TEST-9"}`
	const missing = "node TEST-9 (uid=\"\"): not found"
	tests := []struct {
		name, source, reason string
		op                   model.OpType
		node                 string
		heldUID              bool
		lamport              int64
		payload              string
		jump                 int64 // 0: not wired, the default bound
		allowed              bool
	}{
		{"edit", "pull", missing, model.OpUpdateField, "TEST-9", false, 5, edit, 0, true},
		{"edit found by the sweep", "sweep", missing, model.OpUpdateField, "TEST-9", false, 5, edit, 0, true},
		{"stored reason names another cause", "pull", "lamport_clock 5 is above", model.OpUpdateField, "TEST-9", false, 5, edit, 0, true},
		{"creation without its parent", "pull", "FOREIGN KEY constraint failed", model.OpCreateNode, "TEST-9.1", false, 5, child, 0, true},
		{"clock within the configured bound", "pull", missing, model.OpUpdateField, "TEST-9", false, 100, edit, 1000, true},

		{"task here", "pull", missing, model.OpUpdateField, "TEST-1", false, 5, edit, 0, false},
		{"held push event", "push", missing, model.OpUpdateField, "TEST-9", false, 5, edit, 0, false},
		{"bad value", "pull", missing, model.OpUpdateField, "TEST-9", false, 5, `{"field_name":"priority","new_value":"high"}`, 0, false},
		{"held uid", "pull", "FOREIGN KEY constraint failed", model.OpCreateNode, "TEST-9.1", true, 5, child, 0, false},
		{"clock over the default bound", "pull", missing, model.OpUpdateField, "TEST-9", false, 2 * validator.DefaultMaxLamportJump, edit, 0, false},
		{"clock over the configured bound", "pull", missing, model.OpUpdateField, "TEST-9", false, 5000, edit, 1000, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, st, _ := newTestSyncService(t)
			createAckTasks(t, st, "TEST-1")
			bound := validator.DefaultMaxLamportJump
			if tt.jump > 0 {
				bound = tt.jump
				svc.SetMaxLamportJumpSource(func() int64 { return tt.jump })
			}
			uid := ""
			if tt.heldUID {
				require.NoError(t, st.QueryRow(t.Context(), `SELECT uid FROM nodes WHERE id = 'TEST-1'`).Scan(&uid))
			}
			raw := ackRaw(t, tt.op, tt.node, uid, tt.lamport, tt.payload)
			seedQuarantineAck(t, st, quarantineAckCase{source: tt.source, raw: raw, storedReason: tt.reason})
			q, err := st.QuarantineForAcknowledgement(t.Context(), quarantineAckEventID)
			require.NoError(t, err)

			can, err := service.QuarantineAcknowledgeable(t.Context(), st, q, bound)
			require.NoError(t, err)
			_, ackErr := svc.AcknowledgeQuarantine(t.Context(), quarantineAckEventID, "op-a", "looked up")

			require.Equal(t, tt.allowed, can)
			if tt.allowed {
				require.NoError(t, ackErr)
				require.Equal(t, 1, quarantineAckAuditCount(t, st))
				return
			}
			require.ErrorIs(t, ackErr, model.ErrInvalidInput)
			require.Zero(t, quarantineAckAuditCount(t, st))
		})
	}
}

// TestSyncServiceAcknowledgeQuarantine_MissingTaskCheckFails_NoReceipt: when the
// store cannot be read for the missing task, nothing is recorded.
func TestSyncServiceAcknowledgeQuarantine_MissingTaskCheckFails_NoReceipt(t *testing.T) {
	svc, st, _ := newTestSyncService(t)
	raw := ackRaw(t, model.OpDefer, "TEST-9", "", 5, `{}`)
	seedQuarantineAck(t, st, quarantineAckCase{source: "pull", raw: raw, storedReason: "not found"})
	_, err := st.WriteDB().ExecContext(t.Context(), `DELETE FROM meta WHERE key = 'meta.sync.lamport'`)
	require.NoError(t, err)

	_, err = svc.AcknowledgeQuarantine(t.Context(), quarantineAckEventID, "op-a", "looked up")

	require.ErrorContains(t, err, "check for a missing task")
	require.Zero(t, quarantineAckAuditCount(t, st))
}
