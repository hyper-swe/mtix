// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

// The SQL of the staged checks and the live-store reads of an import
// (MTIX-2.3.2.3.1, FR-7.8). Every statement is a constant, one per lookup, with
// bound values (CLAUDE.md, SQL Rule 1). Each is served by an index or a key, or
// is the single pass its comment says; TestStagedQueries_UseAnIndex pins the
// query plan of every statement in this file (SQL Rule 1b). The stage_ tables
// are in stageSchemaSQL (import_stage.go).

const (
	// The history key of a staged node (uid, else id), by primary key.
	stagedKeyAddSQL = `INSERT OR IGNORE INTO stage_keys (k) VALUES (?)`

	// Whether a staged node has this history key (primary key).
	stagedKeyHasSQL = `SELECT 1 FROM stage_keys WHERE k = ?`

	// A page of one kind of staged element in file order (primary key).
	stagedPageSQL = stageNodePageSQL

	// A page of the live nodes after an id, in id order (primary key).
	liveNodePageSQL = exportNodeSelectSQL + ` WHERE id > ? ORDER BY id LIMIT ?`

	// One live node by id (primary key).
	liveNodeByIDSQL = exportNodeSelectSQL + ` WHERE id = ?`

	// A page of the live dependencies after a key, in key order (the primary key).
	liveDepPageSQL = `SELECT from_id, to_id, dep_type, created_at FROM dependencies
		WHERE (from_id, to_id, dep_type) > (?, ?, ?) ORDER BY from_id, to_id, dep_type LIMIT ?`

	// One live dependency (primary key).
	liveDepSQL = `SELECT 1 FROM dependencies WHERE from_id = ? AND to_id = ? AND dep_type = ?`

	// The history of one task, oldest first (index idx_task_history_uid_ts).
	liveHistoryOfSQL = `SELECT entry_id, task_uid, ts, actor, origin, kind, field, old_value, new_value, event_id
		FROM task_history WHERE task_uid = ? ORDER BY ts, entry_id`

	// A page of the history entries that name no live node (by uid, or by id
	// for a node without a uid), after a key, in the export's order. A range of
	// the history index; each entry probes the nodes by uid (idx_nodes_uid, which
	// needs uid <> '' in the query) and by id.
	liveOrphanPageSQL = `SELECT h.entry_id, h.task_uid, h.ts, h.actor, h.origin, h.kind, h.field, h.old_value, h.new_value, h.event_id
		FROM task_history h
		WHERE (h.task_uid, h.ts, h.entry_id) > (?, ?, ?)
		  AND NOT EXISTS (SELECT 1 FROM nodes n WHERE n.uid = h.task_uid AND n.uid <> '')
		  AND NOT EXISTS (SELECT 1 FROM nodes n WHERE n.id = h.task_uid AND (n.uid IS NULL OR n.uid = ''))
		ORDER BY h.task_uid, h.ts, h.entry_id LIMIT ?`

	// Whether the store holds a history entry (primary key).
	liveHistoryEntrySQL = `SELECT 1 FROM task_history WHERE entry_id = ?`

	// Whether the store holds an inbox event (primary key).
	liveInboxEventSQL = `SELECT 1 FROM sync_events WHERE event_id = ?`

	// Row counts of the tables a replace clears: one pass over each.
	liveCountNodesSQL = `SELECT COUNT(*) FROM nodes`

	liveCountDepsSQL = `SELECT COUNT(*) FROM dependencies`

	liveCountAgentsSQL = `SELECT COUNT(*) FROM agents`

	liveCountSessionsSQL = `SELECT COUNT(*) FROM sessions`

	liveCountSequencesSQL = `SELECT COUNT(*) FROM sequences`
)
