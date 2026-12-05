// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"fmt"
)

// Reads for the relay publish order of MTIX-112.17.16.37.2 (design r3, audit
// r3). A relay peer never receives a task whose creation the publisher has
// not framed, so it would quarantine every later event of that task. The
// publisher therefore frames a journal row only when, on every line of the row
// (its own task, the target of a link or unlink, and the tasks above each),
// the creation of the task is framed before it. These reads give the publisher
// the facts it decides that on; the decision itself is the publisher's.

// RelayOrderCreation is one logged creation of a task: its event id, its
// journal rowid and, when it is recorded in relay_owed, the state it is in
// ("held", "releasing" or "retired"; empty when it is not owed).
type RelayOrderCreation struct {
	EventID string
	Seq     int64
	Owed    string
}

// RelayOrderLine is one task on one line of an event. Depth is 0 for the
// task the line starts at and rises towards the root. Own marks a line that
// starts at the event's own task rather than at a link's target.
type RelayOrderLine struct {
	StartID, TaskID, UID string
	Depth                int
	Own, Deleted         bool
	Creations            []RelayOrderCreation
}

// RelayOrderEvent is what the board and the journal say of one event: its
// rowid and operation, the tasks on its lines, and, when no task of it is on
// the board any more (mtix gc purged it), Gone with the creations of its
// task. UID and NodeID name that task.
type RelayOrderEvent struct {
	Seq          int64
	OpType       string
	UID, NodeID  string
	Gone         bool
	Lines        []RelayOrderLine
	GoneCreation []RelayOrderCreation
}

// Row kinds of relayOrderSubjectsQuery.
const (
	relayOrderKindHeader   = 4
	relayOrderKindLine     = 0
	relayOrderKindCreation = 1
	relayOrderKindGone     = 2
	relayOrderKindGoneMade = 3
)

// relayOrderSubjectsQuery is the query RelayOrderSubjects runs, with the
// bound hex-encoded JSON array of event ids. Every step is a primary-key or
// index lookup (pinned by TestRelayOrderSubjects_ExplainQueryPlan_
// SearchesIndexes): a task with a uid is found by idx_nodes_uid and its
// creation by idx_sync_events_uid (by the creation's uid) or the primary key
// (by its event id); a task without a uid is matched by number among the
// creations without a uid through idx_sync_events_node. The unary plus on
// op_type keeps the planner off idx_sync_events_op_type, which would read
// every creation for each task. Row kinds: 4 the event (uid column holds its
// op, cs its rowid), 0 a task on a line, 1 a creation of that task, 2 an event
// with no task on the board, 3 a creation of that event's task.
func relayOrderSubjectsQuery() string {
	return `
	WITH RECURSIVE
	batch(event_id, rid, uid, node_id, op_type, payload) AS (
		SELECT event_id, rowid, COALESCE(uid, ''), node_id, op_type, payload FROM sync_events
		WHERE event_id IN (SELECT CAST(unhex(value) AS TEXT) FROM json_each(?))),
	start(event_id, id, own) AS (
		SELECT b.event_id, n.id, 1 FROM batch b JOIN nodes n ON n.uid = b.uid AND n.uid <> '' WHERE b.uid <> ''
		UNION
		SELECT b.event_id, n.id, 1 FROM batch b JOIN nodes n ON n.id = b.node_id WHERE b.uid = ''
		UNION
		SELECT b.event_id, n.id, 0 FROM batch b
		JOIN nodes n ON n.id = json_extract(b.payload, '$.depends_on_node_id')
		WHERE +b.op_type IN ('link_dep', 'unlink_dep') AND json_valid(b.payload)),
	line(event_id, start_id, id, parent_id, depth, own) AS (
		SELECT s.event_id, s.id, n.id, n.parent_id, 0, s.own FROM start s JOIN nodes n ON n.id = s.id
		UNION ALL
		SELECT l.event_id, l.start_id, p.id, p.parent_id, l.depth + 1, l.own
		FROM line l JOIN nodes p ON p.id = l.parent_id WHERE l.depth < 64)
	SELECT 4, b.event_id, '', b.node_id, b.op_type, 0, 0, 0, '', b.rid, '' FROM batch b
	UNION ALL
	SELECT 0, l.event_id, l.start_id, n.id, COALESCE(n.uid, ''), l.depth, l.own, n.deleted_at IS NOT NULL, '', 0, ''
	FROM line l JOIN nodes n ON n.id = l.id
	UNION ALL
	SELECT 1, l.event_id, l.start_id, n.id, COALESCE(n.uid, ''), l.depth, l.own, 0, c.event_id, c.rowid,
	       COALESCE((SELECT o.state FROM relay_owed o WHERE o.event_id = c.event_id), '')
	FROM line l CROSS JOIN nodes n ON n.id = l.id
	CROSS JOIN sync_events c ON c.uid = n.uid AND c.uid <> '' AND n.uid <> '' AND +c.op_type = 'create_node'
	UNION ALL
	SELECT 1, l.event_id, l.start_id, n.id, COALESCE(n.uid, ''), l.depth, l.own, 0, c.event_id, c.rowid,
	       COALESCE((SELECT o.state FROM relay_owed o WHERE o.event_id = c.event_id), '')
	FROM line l CROSS JOIN nodes n ON n.id = l.id
	CROSS JOIN sync_events c ON c.event_id = n.uid AND n.uid <> '' AND +c.op_type = 'create_node'
	UNION ALL
	SELECT 1, l.event_id, l.start_id, n.id, COALESCE(n.uid, ''), l.depth, l.own, 0, c.event_id, c.rowid,
	       COALESCE((SELECT o.state FROM relay_owed o WHERE o.event_id = c.event_id), '')
	FROM line l CROSS JOIN nodes n ON n.id = l.id
	CROSS JOIN sync_events c ON c.node_id = n.id AND COALESCE(n.uid, '') = '' AND +c.op_type = 'create_node'
	  AND COALESCE(c.uid, '') = ''
	UNION ALL
	SELECT 2, b.event_id, '', b.node_id, b.uid, 0, 1, 0, '', 0, '' FROM batch b
	WHERE NOT EXISTS (SELECT 1 FROM start s WHERE s.event_id = b.event_id)
	UNION ALL
	SELECT 3, b.event_id, '', b.node_id, b.uid, 0, 1, 0, c.event_id, c.rowid,
	       COALESCE((SELECT o.state FROM relay_owed o WHERE o.event_id = c.event_id), '')
	FROM batch b CROSS JOIN sync_events c ON c.uid = b.uid AND c.uid <> '' AND b.uid <> '' AND +c.op_type = 'create_node'
	WHERE NOT EXISTS (SELECT 1 FROM start s WHERE s.event_id = b.event_id)
	UNION ALL
	SELECT 3, b.event_id, '', b.node_id, b.uid, 0, 1, 0, c.event_id, c.rowid,
	       COALESCE((SELECT o.state FROM relay_owed o WHERE o.event_id = c.event_id), '')
	FROM batch b CROSS JOIN sync_events c ON c.event_id = b.uid AND b.uid <> '' AND +c.op_type = 'create_node'
	WHERE NOT EXISTS (SELECT 1 FROM start s WHERE s.event_id = b.event_id)
	UNION ALL
	SELECT 3, b.event_id, '', b.node_id, b.uid, 0, 1, 0, c.event_id, c.rowid,
	       COALESCE((SELECT o.state FROM relay_owed o WHERE o.event_id = c.event_id), '')
	FROM batch b CROSS JOIN sync_events c ON c.node_id = b.node_id AND b.uid = '' AND +c.op_type = 'create_node'
	  AND COALESCE(c.uid, '') = ''
	WHERE NOT EXISTS (SELECT 1 FROM start s WHERE s.event_id = b.event_id)`
}

// relayOrderRow is one row of relayOrderSubjectsQuery.
type relayOrderRow struct {
	kind                                int
	eventID, startID, taskID, uid, ceID string
	depth                               int
	own, deleted                        bool
	cs                                  int64
	owed                                string
}

// RelayOrderSubjects returns, keyed by event id, what the relay publish order
// needs of each of eventIDs: its tasks on every line with the creations of
// each, or, for an event whose task is gone from the board, the creations of
// that task. An id with no sync_events row is left out. The publisher decides
// from these facts which creations count as framed (FR-21 §6.2).
func (s *Store) RelayOrderSubjects(ctx context.Context, eventIDs []string) (map[string]RelayOrderEvent, error) {
	out := make(map[string]RelayOrderEvent, len(eventIDs))
	if len(eventIDs) == 0 {
		return out, nil
	}
	ids, err := hexIDList(eventIDs)
	if err != nil {
		return nil, fmt.Errorf("read relay order subjects: %w", err)
	}
	rows, err := s.readDB.QueryContext(ctx, relayOrderSubjectsQuery(), ids)
	if err != nil {
		return nil, fmt.Errorf("read relay order subjects: %w", err)
	}
	defer func() { _ = rows.Close() }()
	index := map[string]int{} // event id + start + task -> position in Lines
	for rows.Next() {
		var r relayOrderRow
		if err := rows.Scan(&r.kind, &r.eventID, &r.startID, &r.taskID, &r.uid, &r.depth,
			&r.own, &r.deleted, &r.ceID, &r.cs, &r.owed); err != nil {
			return nil, fmt.Errorf("scan relay order row: %w", err)
		}
		applyRelayOrderRow(out, index, &r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read relay order subjects: %w", err)
	}
	return out, nil
}

// applyRelayOrderRow folds one query row into the events read so far.
func applyRelayOrderRow(out map[string]RelayOrderEvent, index map[string]int, r *relayOrderRow) {
	ev := out[r.eventID]
	key := r.eventID + "\x00" + r.startID + "\x00" + r.taskID
	c := RelayOrderCreation{EventID: r.ceID, Seq: r.cs, Owed: r.owed}
	switch r.kind {
	case relayOrderKindHeader:
		ev.Seq, ev.OpType, ev.NodeID = r.cs, r.uid, r.taskID
	case relayOrderKindLine:
		line := RelayOrderLine{
			StartID: r.startID, TaskID: r.taskID, UID: r.uid, Depth: r.depth, Own: r.own, Deleted: r.deleted}
		if i, ok := index[key]; ok {
			line.Creations = ev.Lines[i].Creations
			ev.Lines[i] = line
		} else {
			index[key] = len(ev.Lines)
			ev.Lines = append(ev.Lines, line)
		}
	case relayOrderKindCreation:
		// The line row of the same union precedes its creations only by
		// accident of the plan, so a creation may arrive first: create it.
		i, ok := index[key]
		if !ok {
			i = len(ev.Lines)
			index[key] = i
			ev.Lines = append(ev.Lines, RelayOrderLine{
				StartID: r.startID, TaskID: r.taskID, UID: r.uid, Depth: r.depth, Own: r.own})
		}
		ev.Lines[i].Creations = append(ev.Lines[i].Creations, c)
	case relayOrderKindGone:
		ev.Gone, ev.UID, ev.NodeID = true, r.uid, r.taskID
	case relayOrderKindGoneMade:
		ev.GoneCreation = append(ev.GoneCreation, c)
	}
	out[r.eventID] = ev
}
