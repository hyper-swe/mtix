// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
)

// Pulled events that wait for a task missing here (MTIX-112.17.16.54).
//
// The stored reason cannot decide this: it is the reason of the first failure
// and is never rewritten, so it may no longer be why the event fails. The rule
// asks, against what the store holds now, the checks a pull makes, in its order:
// admission (clock bound, envelope), then what the apply refuses whatever tasks
// exist (a payload it cannot read, a uid or a number a local task holds). Only
// an event that passes all of them, and lacks a task, is an orphan. An event that
// waits behind quarantined creations is one only if each of them is: one creation
// that another cause refuses keeps the event out for good.

// QuarantinedPullOrphan reports whether the pulled event q stays unapplied only
// because a task it needs has no row here. admit makes the checks a pull makes
// before the apply, against this replica's Lamport clock; its error means
// refused. A held push event and a raw event that does not decode are no
// orphans. It writes nothing. err is a failure reading the store.
func (s *Store) QuarantinedPullOrphan(ctx context.Context, q QuarantinedEvent,
	admit func(e *model.SyncEvent, localLamport int64) error,
) (orphan bool, err error) {
	if q.Source != "pull" && q.Source != "sweep" {
		return false, nil
	}
	tx, err := s.readDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("check orphan %s: %w", format.EventID(q.EventID), err)
	}
	defer func() { _ = tx.Rollback() }()
	local, err := LocalLamport(ctx, tx)
	if err != nil {
		return false, fmt.Errorf("check orphan %s: %w", format.EventID(q.EventID), err)
	}
	w := orphanWalk{tx: tx, admit: admit, local: local, judged: map[string]bool{}}
	return w.orphan(ctx, q.EventID, q.RawEvent)
}

// orphanWalk judges one event and the quarantined creations it waits behind.
// judged holds each event met, by its stored id: true once it is an orphan,
// false while it is being judged. The first event that is no orphan ends the walk.
type orphanWalk struct {
	tx     *sql.Tx
	admit  func(e *model.SyncEvent, localLamport int64) error
	local  int64
	judged map[string]bool
}

// orphan reports whether the event stored as id waits only for a missing task.
// A creation reached twice is judged once. Creations that wait for each other
// (two with one uid) never apply, whatever tasks exist: no orphans. No event is
// judged twice, which bounds the recursion.
func (w orphanWalk) orphan(ctx context.Context, id, raw string) (bool, error) {
	if orphan, met := w.judged[id]; met {
		return orphan, nil
	}
	w.judged[id] = false
	var e model.SyncEvent
	if json.Unmarshal([]byte(raw), &e) != nil || w.admit(&e, w.local) != nil {
		return false, nil
	}
	refused, err := refusedWhateverExists(ctx, w.tx, &e)
	if err != nil || refused {
		return false, err
	}
	creations, err := quarantinedCreatesBehindEvent(ctx, w.tx, &e)
	if err != nil {
		return false, err
	}
	if len(creations) == 0 {
		missing, err := neededTaskMissing(ctx, w.tx, &e)
		w.judged[id] = missing
		return missing, err
	}
	for _, c := range creations {
		if orphan, err := w.orphan(ctx, c.id, c.raw); err != nil || !orphan {
			return false, err
		}
	}
	w.judged[id] = true
	return true, nil
}

// refusedWhateverExists reports whether the apply of e fails for a reason that
// no missing task explains: the event or its payload is invalid, or a uid or a
// number it names is held by a local task. It asks the apply's own checks.
func refusedWhateverExists(ctx context.Context, tx *sql.Tx, e *model.SyncEvent) (bool, error) {
	if e.Validate() != nil || !payloadApplies(e) {
		return true, nil
	}
	if null, err := writesNullToRequiredColumn(ctx, tx, e); err != nil || null {
		return null, err
	}
	err := heldByLocalTask(ctx, tx, e)
	if errors.Is(err, ErrNumberHeldByPendingCreate) || errors.Is(err, model.ErrConflict) {
		return true, nil
	}
	return false, err
}

// writesNullToRequiredColumn reports whether e is an update_field without a new
// value for a column that takes no NULL, as title: the apply writes NULL and
// fails. The table itself says which columns those are. issue_type has its own
// applier and decoder. The caller checked the payload.
func writesNullToRequiredColumn(ctx context.Context, tx *sql.Tx, e *model.SyncEvent) (bool, error) {
	if e.OpType != model.OpUpdateField {
		return false, nil
	}
	var p model.UpdateFieldPayload
	if json.Unmarshal(e.Payload, &p) != nil || len(p.NewValue) > 0 || p.FieldName == "issue_type" {
		return false, nil
	}
	var required bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM pragma_table_info('nodes') WHERE name = ? AND "notnull" = 1)`,
		p.FieldName).Scan(&required); err != nil {
		return false, fmt.Errorf("event %s: check column %s: %w", format.EventID(e.EventID), p.FieldName, err)
	}
	return required, nil
}

// payloadApplies reports whether the apply can read the payload of e. The apply
// of an update_field reads the new value only after it found the task, so a
// missing task would hide a bad value; it is read here. Labels are stored as they
// come and read back as a list of strings for the content hash. The workflow ops and a
// delete never fail on their payload.
func payloadApplies(e *model.SyncEvent) bool {
	switch e.OpType {
	case model.OpCreateNode:
		return json.Unmarshal(e.Payload, &model.CreateNodePayload{}) == nil
	case model.OpUpdateField:
		var p model.UpdateFieldPayload
		if json.Unmarshal(e.Payload, &p) != nil || !allowedUpdateFields[p.FieldName] {
			return false
		}
		if p.FieldName == "labels" && len(p.NewValue) > 0 {
			return json.Unmarshal(p.NewValue, &[]string{}) == nil
		}
		_, err := decodeNewValueForColumn(p.FieldName, p.NewValue)
		return err == nil
	case model.OpComment:
		var p model.CommentPayload
		return json.Unmarshal(e.Payload, &p) == nil && (p.Annotation == nil || p.Annotation.ID != "")
	case model.OpLinkDep:
		return json.Unmarshal(e.Payload, &model.LinkDepPayload{}) == nil
	case model.OpUnlinkDep:
		return json.Unmarshal(e.Payload, &model.UnlinkDepPayload{}) == nil
	case model.OpSetAcceptance:
		return json.Unmarshal(e.Payload, &model.SetAcceptancePayload{}) == nil
	case model.OpSetPrompt:
		return json.Unmarshal(e.Payload, &model.SetPromptPayload{}) == nil
	}
	return true
}

// heldByLocalTask returns the apply's refusal when a uid or a number e names is
// held by a local task, nil when none is. The caller checked the payload.
func heldByLocalTask(ctx context.Context, tx *sql.Tx, e *model.SyncEvent) error {
	switch e.OpType {
	case model.OpCreateNode:
		if err := refusePendingNumber(ctx, tx, e.EventID, parentOf(e)); err != nil {
			return err
		}
		uid := e.UID
		if uid == "" {
			uid = e.EventID // as applyCreateNode
		}
		if err := refuseUIDHeldByOtherNode(ctx, tx, e, uid); err != nil {
			return err
		}
		// Its own number, which need not lie below parent_id. No row: not held.
		if err := refuseHeldNumber(ctx, tx, e, uid, false); !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return nil
	case model.OpLinkDep, model.OpUnlinkDep:
		if _, err := fromIDForDepEdge(ctx, tx, e); err != nil {
			return err
		}
		return refusePendingNumber(ctx, tx, e.EventID, linkTarget(e))
	}
	if _, err := resolveNodeRef(ctx, tx, e); err != nil && !errors.Is(err, model.ErrNotFound) {
		return err
	}
	return nil
}

// neededTaskMissing reports whether a task e cannot be applied without has no
// row here: the parent of a creation, either end of a link, otherwise the
// event's own task. A soft-deleted task has a row. A delete or unlink of an
// absent task is a no-op that applies, so it needs none.
func neededTaskMissing(ctx context.Context, tx *sql.Tx, e *model.SyncEvent) (bool, error) {
	switch e.OpType {
	case model.OpDelete, model.OpUnlinkDep:
		return false, nil
	case model.OpCreateNode:
		parent := parentOf(e)
		if parent == "" {
			return false, nil
		}
		return taskMissing(ctx, tx, e.EventID, "", parent)
	case model.OpLinkDep:
		from, err := fromIDForDepEdge(ctx, tx, e)
		if err != nil {
			return false, err
		}
		missing, err := taskMissing(ctx, tx, e.EventID, "", from)
		if err != nil || missing {
			return missing, err
		}
		return taskMissing(ctx, tx, e.EventID, "", linkTarget(e))
	}
	return taskMissing(ctx, tx, e.EventID, e.UID, e.NodeID)
}

// parentOf returns the parent a creation names, "" for a root task.
func parentOf(e *model.SyncEvent) string {
	var p model.CreateNodePayload
	if json.Unmarshal(e.Payload, &p) != nil {
		return ""
	}
	return p.ParentID
}

// taskMissing reports whether no row here is the task with this uid or, when
// the event or the row has no uid, with this number. A number held by a task
// with another uid is another task (ADR-003 §3).
func taskMissing(ctx context.Context, tx *sql.Tx, eventID, uid, number string) (bool, error) {
	var held bool
	// The uid probe is served by the partial idx_nodes_uid, the number by the primary key.
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM nodes WHERE uid = ? AND uid <> '')
		    OR EXISTS(SELECT 1 FROM nodes WHERE id = ? AND (? = '' OR COALESCE(uid, '') = ''))`,
		uid, number, uid).Scan(&held); err != nil {
		return false, fmt.Errorf("event %s: check task %s: %w", format.EventID(eventID), number, err)
	}
	return !held, nil
}
