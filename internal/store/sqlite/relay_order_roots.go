// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"fmt"
)

// relayRootTasksQuery is the query RelayRootTasks runs: the creation events of
// the journal rows in (after, upTo], by primary key range, each joined to the
// tasks that carry its uid by idx_nodes_uid (one probe per creation). A row is
// a task of the event and whether it is deleted or under a parent. There is no
// GROUP BY, so no sorter; RelayRootTasks folds the rows. The unary plus on
// op_type keeps the planner off idx_sync_events_op_type.
const relayRootTasksQuery = `
	SELECT e.uid, COALESCE(n.parent_id, '') <> '' OR n.deleted_at IS NOT NULL
	FROM sync_events e JOIN nodes n ON n.uid = e.uid AND n.uid <> ''
	WHERE e.rowid > ? AND e.rowid <= ? AND +e.op_type = 'create_node' AND e.uid <> ''`

// RelayRootTasks returns the uids of the creation events in the journal rows
// (after, upTo] whose task is on the board, live and under no parent (FR-21
// §6.2, the relay publish order). Such a task has one line, itself, so the
// creation of it that its events need is that creation event: the publisher
// frames the event without reading its lines (RelayOrderSubjects). A uid that
// names no task on the board, a deleted task or one under a parent, or that
// is shared by tasks of which any is deleted or under a parent, is left out
// and goes through RelayOrderSubjects as before. A range wider than the rows
// the caller read only adds uids it never asks about.
// TestRelayRootTasks_AgreesWithRelayOrderSubjects pins the two reads together.
func (s *Store) RelayRootTasks(ctx context.Context, after, upTo int64) (map[string]bool, error) {
	out := make(map[string]bool)
	if upTo <= after {
		return out, nil
	}
	rows, err := s.readDB.QueryContext(ctx, relayRootTasksQuery, after, upTo)
	if err != nil {
		return nil, fmt.Errorf("read relay root tasks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	notRoot := map[string]bool{}
	for rows.Next() {
		var uid string
		var placed bool
		if err := rows.Scan(&uid, &placed); err != nil {
			return nil, fmt.Errorf("scan relay root task: %w", err)
		}
		out[uid] = true
		notRoot[uid] = notRoot[uid] || placed
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read relay root tasks: %w", err)
	}
	for uid := range notRoot {
		if notRoot[uid] {
			delete(out, uid)
		}
	}
	return out, nil
}
