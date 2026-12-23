// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
)

func TestDecisionRewindSubject(t *testing.T) {
	for _, op := range []string{"rename", "reparent", "renumber", "adopt", "older rename"} {
		t.Run(op, func(t *testing.T) {
			s, db, dir := reconcileTestStore(t)
			seedRecoveryMachineHash(t, s)
			seedTree(t, s)
			emitRewind(t, s, rewindRequest, "MTIX-2", model.OpComment, decisionComment)
			emitRewind(t, s, rewindTail, "MTIX-2", model.OpDelete, "{}")
			rewindExec(t, db, "UPDATE decision_index_meta SET rebuilt_at=?", "previous")
			hash := rewindScalar[string](t, db, "SELECT payload_sha256 FROM decision_events")
			uid := rewindScalar[string](t, db, "SELECT uid FROM nodes WHERE id=?", "MTIX-2")
			path := "MTIX-2"
			switch op {
			case "rename":
				_, err := RenameTo(t.Context(), s, dir, "NEW")
				require.NoError(t, err)
				path = "NEW-2"
			case "reparent":
				seedParentForImport(t, s, "PROJ-7")
				_, err := ImportAs(t.Context(), s, dir, "PROJ-7")
				require.NoError(t, err)
				path = rewindScalar[string](t, db, "SELECT id FROM nodes WHERE uid=?", uid)
			case "renumber":
				var err error
				path, err = s.RenumberForHubRejection(t.Context(), uid)
				require.NoError(t, err)
			case "adopt":
				uid = rewindReply
				replaceRewindUID(t, s, path, uid)
			case "older rename":
				path = "NEW-2"
				rewindExec(t, db, "UPDATE nodes SET id=? WHERE id=?", path, "MTIX-2")
				rewindExec(t, db, "UPDATE sync_events SET node_id=? WHERE node_id=?", path, "MTIX-2")
				require.NoError(t, s.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
			}
			gotUID, gotPath, _, err := s.DecisionTicket(t.Context(), rewindRequest)
			require.NoError(t, err)
			require.Equal(t, uid, gotUID)
			require.Equal(t, path, gotPath)
			require.Equal(t, hash, rewindScalar[string](t, db, "SELECT payload_sha256 FROM decision_events"))
			// Each variant changes an effective legacy delete input even with an intact watermark.
			require.Equal(t, 1, rewindScalar[int](t, db, "SELECT rebuilt_at IS NOT ? FROM decision_index_meta", "previous"))
		})
	}
}

func replaceRewindUID(t *testing.T, s *Store, path, uid string) {
	t.Helper()
	data, err := s.Export(t.Context(), "", "")
	require.NoError(t, err)
	for i, n := range data.Nodes {
		if n.ID == path {
			data.Nodes[i].UID = uid
		}
	}
	require.NoError(t, RecomputeExportChecksum(data))
	_, err = s.Import(t.Context(), data, ImportModeReplace, true)
	require.NoError(t, err)
}

func TestDecisionRewindUIDCarryAtWatermark(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	emitRewind(t, s, rewindTail, "MTIX-1", model.OpCreateNode, `{"title":"node"}`)
	require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
		return carryAdoptedUID(t.Context(), tx, "MTIX-1", rewindTail, rewindReply)
	}))
	require.Equal(t, rewindReply, rewindScalar[string](t, db, "SELECT watermark_event_id FROM decision_index_meta"))
}

func TestDecisionRewindVacuum(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	emitRewind(t, s, rewindReply, "MTIX-1", model.OpComment, "{}")
	emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	rewindExec(t, db, "DELETE FROM sync_events WHERE event_id=?", rewindReply)
	// Production indexes can preserve implicit rowids. Verify that snapshot too.
	path := filepath.Join(t.TempDir(), "snapshot.db")
	_, err := s.Backup(t.Context(), path)
	require.NoError(t, err)
	restored, err := New(path, s.logger)
	require.NoError(t, err)
	defer func() { require.NoError(t, restored.Close()) }()
	_, _, _, err = restored.DecisionTicket(t.Context(), rewindRequest)
	require.NoError(t, err)
	// A disposable copy without secondary/PK indexes lets real VACUUM compact rowids.
	rewindExec(t, db, "CREATE TABLE compact AS SELECT * FROM sync_events")
	rewindExec(t, db, "UPDATE compact SET rowid=2")
	rewindExec(t, db, "DROP TABLE sync_events")
	rewindExec(t, db, "ALTER TABLE compact RENAME TO sync_events")
	require.Equal(t, 2, rewindScalar[int](t, db, "SELECT rowid FROM sync_events"))
	rewindExec(t, db, "VACUUM")
	require.Equal(t, 1, rewindScalar[int](t, db, "SELECT rowid FROM sync_events"))
	require.Equal(t, 2, rewindScalar[int](t, db, "SELECT watermark_rowid FROM decision_index_meta"))
	require.Equal(t, rewindRequest, rewindScalar[string](t, db, "SELECT event_id FROM decision_events JOIN sync_events USING(event_id)"))
	require.NoError(t, s.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
	require.Equal(t, 1, rewindScalar[int](t, db, "SELECT journal_rowid FROM decision_events"))
}

func TestDecisionRewindRestoreMissingWatermark(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	rewindExec(t, db, "DELETE FROM decision_index_meta")
	restored, err := New(s.dbPath, s.logger)
	require.NoError(t, err)
	defer func() { require.NoError(t, restored.Close()) }()
	// The writable open repairs the index (ADR-008 3.3).
	require.Equal(t, rewindRequest, rewindScalar[string](t, db, "SELECT watermark_event_id FROM decision_index_meta"))
}

func TestDecisionRewindLegacyDeleteBelowWatermark(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	emitRewind(t, s, rewindReply, "MTIX-1", model.OpDelete, "{}")
	emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	rewindExec(t, db, "UPDATE decision_index_meta SET rebuilt_at=?", "previous")
	rewindExec(t, db, "DELETE FROM sync_events WHERE event_id=?", rewindReply)
	require.NoError(t, s.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
	require.Equal(t, 1, rewindScalar[int](t, db, "SELECT rebuilt_at IS NOT ? FROM decision_index_meta", "previous"))
	require.Equal(t, 2, rewindScalar[int](t, db, "SELECT count(*) FROM decision_first_seen"))
}

func TestDecisionRewindLegacyPayload(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	// An older restored-envelope writer can change the decision bytes under its existing ID.
	rewindExec(t, db, "UPDATE sync_events SET payload=? WHERE event_id=?", `{"decision":{"kind":"request","v":2}}`, rewindRequest)
	require.NoError(t, s.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
	require.Equal(t, "unsupported", rewindScalar[string](t, db, "SELECT coalesce(invalid_reason,'') FROM decision_index"))
}

func TestDecisionRewindNodeOnlyMove(t *testing.T) {
	s, db, _ := reconcileTestStore(t)
	seedRecoveryMachineHash(t, s)
	seedTree(t, s)
	emitRewind(t, s, rewindRequest, "MTIX-2", model.OpComment, decisionComment)
	require.NoError(t, s.RenumberSubtree(t.Context(), "MTIX-2", 9))
	require.Equal(t, "MTIX-2", rewindScalar[string](t, db, "SELECT node_id FROM sync_events WHERE event_id=?", rewindRequest))
	// ADR-008 s3.3 (lead ruling 2026-12-07): the ticket is resolved at read time
	// from the journal row by event_id. The uid is the stable identity; a node-only
	// renumber does not rewrite the journal's display id (DESIGN PROPOSAL: resolve
	// the display id through nodes.uid; see lane266 notes).
	uid, path, _, err := s.DecisionTicket(t.Context(), rewindRequest)
	require.NoError(t, err)
	require.Equal(t, rewindScalar[string](t, db, "SELECT uid FROM nodes WHERE id=?", "MTIX-9"), uid)
	require.Equal(t, "MTIX-2", path)
}

func TestDecisionRewindExternalMissingWatermark(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	rewindExec(t, db, "DELETE FROM decision_index_meta")
	require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
		var id string
		// Even the first write callback must see the recovered scan position.
		if err := tx.QueryRowContext(t.Context(), "SELECT watermark_event_id FROM decision_index_meta").Scan(&id); err != nil {
			return err
		}
		require.Equal(t, rewindRequest, id)
		return nil
	}))
}

func TestDecisionSchema_InitialVersionIsCurrent(t *testing.T) {
	_, db := emitTestStore(t)
	require.Equal(t, decisionProjectorVersion, rewindScalar[int](t, db, "SELECT projector_version FROM decision_index_meta WHERE id=1"))
}

func TestDecisionRewind_PreTrackingSnapshot_RebuildsOnOpen(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	// A version 1 snapshot could have been rewritten before it had a change trigger.
	rewindExec(t, db, "DROP TRIGGER IF EXISTS decision_comment_changed")
	rewindExec(t, db, "UPDATE decision_index_meta SET projector_version=1")
	rewindExec(t, db, "UPDATE sync_events SET payload=? WHERE event_id=?", `{"decision":{"kind":"request","v":2}}`, rewindRequest)
	path := filepath.Join(t.TempDir(), "old-snapshot.db")
	_, err := s.Backup(t.Context(), path)
	require.NoError(t, err)
	restored, err := New(path, s.logger)
	require.NoError(t, err)
	defer func() { require.NoError(t, restored.Close()) }()
	// The writable open rebuilds the index (ADR-008 3.3).
	var reason string
	require.NoError(t, restored.QueryRow(t.Context(), "SELECT invalid_reason FROM decision_index WHERE decision_id=?", rewindRequest).Scan(&reason))
	require.Equal(t, "unsupported", reason)
}

func TestDecisionRewind_LegacyWipeAndReuse_HealsBeforeWrite(t *testing.T) {
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	// Replace the whole journal without touching any projection. Reuse rowid 1
	// with an ordinary comment so check 1 must compare its bound ID as well.
	rewindExec(t, db, "CREATE TEMP TABLE previous AS SELECT * FROM sync_events")
	rewindExec(t, db, "DELETE FROM sync_events")
	rewindExec(t, db, "UPDATE previous SET event_id=?,payload=?", rewindTail, "{}")
	rewindExec(t, db, "INSERT INTO sync_events SELECT * FROM previous")
	require.Equal(t, 1, rewindScalar[int](t, db, "SELECT rowid FROM sync_events"))
	require.NoError(t, s.WithTx(t.Context(), func(tx *sql.Tx) error {
		var cards int
		if err := tx.QueryRowContext(t.Context(), "SELECT count(*) FROM decision_index").Scan(&cards); err != nil {
			return err
		}
		require.Zero(t, cards)
		return nil
	}))
	require.Equal(t, rewindTail, rewindScalar[string](t, db, "SELECT watermark_event_id FROM decision_index_meta"))
	require.Equal(t, 1, rewindScalar[int](t, db, "SELECT count(*) FROM decision_first_seen"))
}

// DecisionProjectorVersionForTest exposes decisionProjectorVersion to the
// external sqlite_test package.
const DecisionProjectorVersionForTest = decisionProjectorVersion

var decisionRewriteTriggers = []string{"decision_delete_removed", "decision_delete_changed", "decision_comment_changed"}

// storeWithoutRewriteTriggers opens a store as an unreleased build left it
// (MTIX-219.53): version 1 tables never had the triggers, and a version 2 build
// rebuilt such a store without adding them. The journal holds a delete event
// below a decision comment at the watermark.
func storeWithoutRewriteTriggers(t *testing.T, version int) (*Store, *sql.DB) {
	t.Helper()
	s, db := emitTestStore(t)
	seedRecoveryMachineHash(t, s)
	emitRewind(t, s, rewindReply, "MTIX-1", model.OpDelete, "{}")
	emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	for _, name := range decisionRewriteTriggers {
		rewindExec(t, db, "DROP TRIGGER "+name)
	}
	rewindExec(t, db, "UPDATE decision_index_meta SET projector_version=?", version)
	upgraded, err := New(s.dbPath, s.logger)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, upgraded.Close()) })
	// The writable open rebuilds a store of another projector version.
	require.Equal(t, decisionProjectorVersion, rewindScalar[int](t, db, "SELECT projector_version FROM decision_index_meta"))
	return upgraded, db
}

func TestDecisionRewrite_OlderStore_OpenInstallsTriggers(t *testing.T) {
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("version %d", version), func(t *testing.T) {
			_, db := storeWithoutRewriteTriggers(t, version)
			for _, name := range decisionRewriteTriggers {
				require.Equal(t, 1, rewindScalar[int](t, db, "SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name=?", name), name)
			}
			require.Equal(t, decisionProjectorVersion, rewindScalar[int](t, db, "SELECT projector_version FROM decision_index_meta"))
		})
	}
}

func TestDecisionRewrite_OlderStore_DetectsOlderWriter(t *testing.T) {
	for _, tc := range []struct{ name, rewrite, event string }{
		{"delete event removed", "DELETE FROM sync_events WHERE event_id=?", rewindReply},
		{"delete event changed", `UPDATE sync_events SET payload='{"path":"MTIX-2"}' WHERE event_id=?`, rewindReply},
		{"decision comment changed", `UPDATE sync_events SET payload='{"decision":{"kind":"request","v":2}}' WHERE event_id=?`, rewindRequest},
	} {
		for _, version := range []int{1, 2} {
			t.Run(fmt.Sprintf("version %d, %s", version, tc.name), func(t *testing.T) {
				s, db := storeWithoutRewriteTriggers(t, version)
				require.NoError(t, s.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
				rewindExec(t, db, "UPDATE decision_index_meta SET rebuilt_at=?", "previous")
				// Neither the watermark nor the indexed event identities show this rewrite.
				rewindExec(t, db, tc.rewrite, tc.event)
				require.NoError(t, s.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
				require.Equal(t, 1, rewindScalar[int](t, db, "SELECT rebuilt_at IS NOT ? FROM decision_index_meta", "previous"))
				require.Equal(t, decisionProjectorVersion, rewindScalar[int](t, db, "SELECT projector_version FROM decision_index_meta"))
			})
		}
	}
}

func TestDecisionRewrite_CurrentStore_IsNotRebuiltAgain(t *testing.T) {
	s, db := storeWithoutRewriteTriggers(t, 1)
	require.NoError(t, s.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
	// A change on another connection makes the next write inspect the index again.
	rewindExec(t, db, "UPDATE decision_index_meta SET rebuilt_at=?", "previous")
	require.NoError(t, s.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
	require.Equal(t, "previous", rewindScalar[string](t, db, "SELECT rebuilt_at FROM decision_index_meta"))
	reopened, err := New(s.dbPath, s.logger)
	require.NoError(t, err)
	defer func() { require.NoError(t, reopened.Close()) }()
	require.NoError(t, reopened.WithTx(t.Context(), func(*sql.Tx) error { return nil }))
	require.Equal(t, "previous", rewindScalar[string](t, db, "SELECT rebuilt_at FROM decision_index_meta"))
}

// The doctor's staleness probe is a read: it repairs nothing on an open store.
func TestDecisionDoctorLeavesOlderTriggersAndVersionAlone(t *testing.T) {
	s, db := emitTestStore(t)
	for _, name := range decisionRewriteTriggers {
		rewindExec(t, db, "DROP TRIGGER "+name)
	}
	rewindExec(t, db, "UPDATE decision_index_meta SET projector_version=1")
	stale, err := s.DecisionIndexStale(t.Context())
	require.NoError(t, err)
	require.True(t, stale)
	require.Equal(t, 1, rewindScalar[int](t, db, "SELECT projector_version FROM decision_index_meta"))
	for _, name := range decisionRewriteTriggers {
		require.Zero(t, rewindScalar[int](t, db, "SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name=?", name))
	}
}
