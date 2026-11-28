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

// relayUnblockNeverForwards decides, at gateway ingest, whether a relay-origin
// event is mirrored 'applied' with no forward marker (never pushed to the hub)
// instead of 'pending' plus marker (MTIX-289.1.2.3, design G1/C1).
//
// It matches only the auto-unblock shape: a transition_status from blocked to
// open or in_progress (from blocked those two targets are auto-only, so a
// manual transition cannot match). Every other event, and every other target
// (cancelled, invalidated, done, a repair), is forwarded as before. The rule
// is never keyed on the reason text. The unblock is withheld from the hub
// unless the dependent X has at least one hub-published blocker; X with no
// blocker row left withholds too. No sync op is added and nothing is written.
func relayUnblockNeverForwards(ctx context.Context, tx *sql.Tx, e *model.SyncEvent) (bool, error) {
	if e.OpType != model.OpTransitionStatus {
		return false, nil
	}
	var p model.TransitionStatusPayload
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		return false, fmt.Errorf("decode transition payload of %s: %w", format.EventID(e.EventID), err)
	}
	if p.From != model.StatusBlocked || (p.To != model.StatusOpen && p.To != model.StatusInProgress) {
		return false, nil
	}
	xID, found, err := relayUnblockTarget(ctx, tx, e)
	if err != nil || !found {
		return false, err
	}
	blockers, err := relayBlockersOf(ctx, tx, xID)
	if err != nil {
		return false, err
	}
	for _, b := range blockers {
		published, err := blockerHubPublished(ctx, tx, b, xID)
		if err != nil {
			return false, err
		}
		if published {
			return false, nil
		}
	}
	return true, nil
}

// relayUnblockTarget resolves the dependent X by uid first, as the apply does.
func relayUnblockTarget(ctx context.Context, tx *sql.Tx, e *model.SyncEvent) (string, bool, error) {
	query, arg := `SELECT id FROM nodes WHERE id = ? AND deleted_at IS NULL`, e.NodeID
	if e.UID != "" {
		query, arg = `SELECT id FROM nodes WHERE uid = ? AND uid <> '' AND deleted_at IS NULL`, e.UID
	}
	var id string
	err := tx.QueryRowContext(ctx, query, arg).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("resolve unblock target %s: %w", format.EventID(e.EventID), err)
	}
	return id, true, nil
}

// relayBlocker is one blocker row of a dependent: its id and uid (” if none).
type relayBlocker struct{ id, uid string }

// relayBlockersSQL reads the blockers of a dependent through idx_deps_to.
const relayBlockersSQL = `
	SELECT d.from_id, COALESCE(n.uid, '')
	FROM dependencies d JOIN nodes n ON n.id = d.from_id
	WHERE d.to_id = ? AND d.dep_type = ?`

// relayBlockersOf lists the blockers of xID through idx_deps_to.
func relayBlockersOf(ctx context.Context, tx *sql.Tx, xID string) ([]relayBlocker, error) {
	rows, err := tx.QueryContext(ctx, relayBlockersSQL, xID, string(model.DepTypeBlocks))
	if err != nil {
		return nil, fmt.Errorf("read blockers of %s: %w", xID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []relayBlocker
	for rows.Next() {
		var b relayBlocker
		if err := rows.Scan(&b.id, &b.uid); err != nil {
			return nil, fmt.Errorf("scan blocker of %s: %w", xID, err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read blockers of %s: %w", xID, err)
	}
	return out, nil
}

// relayLinkLookupSQL is the latest link_dep of blocker uid -> dependent X by
// the LWW order, read through idx_sync_events_uid (the link is journaled under
// the blocker, not under X). The payload dep_type must match (a later related
// or duplicates link B->X must not decide the blocks link). The unary plus
// keeps the planner on that index. Args: blocker uid, X node id, dep type.
const relayLinkLookupSQL = `
	SELECT event_id, sync_status FROM sync_events
	WHERE uid = ? AND uid <> '' AND +op_type = 'link_dep'
	  AND json_extract(payload, '$.depends_on_node_id') = ?
	  AND json_extract(payload, '$.dep_type') = ?
	ORDER BY lamport_clock DESC, wall_clock_ts DESC, author_machine_hash ASC
	LIMIT 1`

// blockerHubPublished: (i) the latest blocks link_dep B->X is pushed or applied
// with no push-hold row, and (ii) B's create row is pushed or applied with no
// push-hold row. A pending or conflicted row, or a held one, is not hub-published
// (a conflicted create withholds). A uid-less B is not hub-published. A link or
// create row that cannot be found counts as hub-published (pre-journal or
// backfilled data fails toward forwarding, today's behavior).
//
// Writers of sync_status='applied' for a link_dep row (H5 inventory): the
// hub-pull mirror (mirrorIncomingEvent, non-relay), which is hub-known by
// definition; the relay-unblock withholding above writes only transition_status;
// import_inbox_retained.go writes comments only. A push-quarantine accept marks
// no row 'applied' (it sets 'pushed', cmd/mtix/sync_push.go). Residual: none new.
func blockerHubPublished(ctx context.Context, tx *sql.Tx, b relayBlocker, xID string) (bool, error) {
	if b.uid == "" {
		return false, nil
	}
	linkID, err := hubSettledEvent(ctx, tx, relayLinkLookupSQL, b.uid, xID, string(model.DepTypeBlocks))
	if err != nil || !linkID {
		return false, err
	}
	// B's create event id equals B's uid (schema.go: create self-anchor).
	return hubSettledEvent(ctx, tx,
		`SELECT event_id, sync_status FROM sync_events WHERE event_id = ?`, b.uid)
}

// hubSettledEvent runs a one-row (event_id, sync_status) lookup and reports
// whether that row is hub-settled: pushed or applied, with no push-hold row.
// No row at all is settled.
func hubSettledEvent(ctx context.Context, tx *sql.Tx, query string, args ...any) (bool, error) {
	var id, status string
	err := tx.QueryRowContext(ctx, query, args...).Scan(&id, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read blocker event: %w", err)
	}
	if status != string(model.SyncStatusPushed) && status != string(model.SyncStatusApplied) {
		return false, nil
	}
	var held int
	err = tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sync_quarantine WHERE event_id = ? AND source = 'push'`, id).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("read push hold %s: %w", format.EventID(id), err)
	}
	return held == 0, nil
}
