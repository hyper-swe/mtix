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

// Events behind a quarantined creation (MTIX-95.37).
//
// INVARIANT: a pulled event about a task whose create_node is in
// sync_quarantine is never applied before that creation, and never applied
// as a no-op. Some appliers treat "no such task" as nothing to do (a delete,
// SYNC-DESIGN §8.3); for an event behind a quarantined creation that would
// record the event as applied and lose it, and the retry of the creation
// would then bring back a task the teammate deleted. So such an event is
// itself quarantined, and the retry, which runs in Lamport order, applies it
// after the creation, or keeps it queued while the creation cannot apply.

// ErrBehindQuarantinedCreate is the refusal of an event whose task, parent or
// link target belongs to a creation that is quarantined.
var ErrBehindQuarantinedCreate = errors.New("depends on a quarantined create")

// quarantinedCreatesBehind selects every quarantined pull or sweep creation
// (never a held push event) whose uid is the event's uid, or whose number is
// one the event depends on. createsBehindArgs gives its arguments.
const quarantinedCreatesBehind = `
		  FROM sync_quarantine q
		 WHERE q.source <> 'push' AND q.event_id <> ? AND json_valid(q.raw_event)
		   AND json_extract(q.raw_event, '$.op_type') = 'create_node'
		   AND ((? <> '' AND COALESCE(NULLIF(json_extract(q.raw_event, '$.uid'), ''), q.event_id) = ?)
		        OR json_extract(q.raw_event, '$.node_id') IN (SELECT CAST(unhex(value) AS TEXT) FROM json_each(?)))
		 ORDER BY q.event_id`

// createsBehindArgs returns the arguments of quarantinedCreatesBehind for e.
func createsBehindArgs(e *model.SyncEvent) ([]any, error) {
	numbers, err := hexIDList(dependencyNumbers(e))
	if err != nil {
		return nil, fmt.Errorf("event %s: encode numbers: %w", format.EventID(e.EventID), err)
	}
	return []any{e.EventID, e.UID, e.UID, numbers}, nil
}

// QuarantinedCreateBehind returns the id of a quarantined pulled creation
// that e depends on, or "" when it depends on none, in the caller's
// transaction. e depends on a creation when it carries the creation's uid
// (the uid its event carries, else the event's own id); when it is a
// creation, when its parent_id; when it is a link or unlink, when its target;
// when it has no uid, when its own number, is the creation's number or lies
// below it. The creation's own event never depends on itself.
//
// The task numbers it matches come from events that passed the node id
// grammar (validator.ValidateEventNodeIDs, MTIX-187), so in production they
// are ASCII; they are bound as a hex list like every id list
// (MTIX-187.7.15), so an arbitrary byte sequence still matches only itself.
func QuarantinedCreateBehind(ctx context.Context, tx *sql.Tx, e *model.SyncEvent) (string, error) {
	args, err := createsBehindArgs(e)
	if err != nil {
		return "", err
	}
	var id string
	// One is enough to refuse e: the first by event id.
	err = tx.QueryRowContext(ctx, `SELECT q.event_id`+quarantinedCreatesBehind+` LIMIT 1`, args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("event %s: check quarantined creations: %w", format.EventID(e.EventID), err)
	}
	return id, nil
}

// quarantinedCreate is a retained creation: its stored event id and raw event.
type quarantinedCreate struct{ id, raw string }

// quarantinedCreatesBehindEvent returns every creation that
// QuarantinedCreateBehind chooses from, by event id (MTIX-112.17.16.54).
func quarantinedCreatesBehindEvent(ctx context.Context, tx *sql.Tx, e *model.SyncEvent) ([]quarantinedCreate, error) {
	args, err := createsBehindArgs(e)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT q.event_id, q.raw_event`+quarantinedCreatesBehind, args...)
	if err != nil {
		return nil, fmt.Errorf("event %s: list quarantined creations: %w", format.EventID(e.EventID), err)
	}
	defer func() { _ = rows.Close() }()
	var out []quarantinedCreate
	for rows.Next() {
		var c quarantinedCreate
		if err := rows.Scan(&c.id, &c.raw); err != nil {
			return nil, fmt.Errorf("event %s: read quarantined creation: %w", format.EventID(e.EventID), err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("event %s: list quarantined creations: %w", format.EventID(e.EventID), err)
	}
	return out, nil
}

// dependencyNumbers returns the numbers whose quarantined creation e depends
// on by number: the parent of a creation and each task above it, the target
// of a link or unlink and each task above it, and, for an event without a uid,
// its own number and each task above it. A creation's own number is left out.
func dependencyNumbers(e *model.SyncEvent) []string {
	var out []string
	switch e.OpType {
	case model.OpCreateNode:
		var p model.CreateNodePayload
		if json.Unmarshal(e.Payload, &p) == nil {
			out = append(out, nodeLineOf(p.ParentID)...)
		}
		return out
	case model.OpLinkDep, model.OpUnlinkDep:
		out = append(out, nodeLineOf(linkTarget(e))...)
	}
	if e.UID == "" {
		out = append(out, nodeLineOf(e.NodeID)...)
	}
	return out
}
