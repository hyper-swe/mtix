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

	// The content hash of one live node, NULL or not (primary key).
	liveNodeHashSQL = `SELECT content_hash FROM nodes WHERE id = ?`

	// A page of the live dependencies after a key, in key order (the primary key).
	liveDepPageSQL = `SELECT from_id, to_id, dep_type, created_at FROM dependencies
		WHERE (from_id, to_id, dep_type) > (?, ?, ?) ORDER BY from_id, to_id, dep_type LIMIT ?`

	// One live dependency (primary key).
	liveDepSQL = `SELECT 1 FROM dependencies WHERE from_id = ? AND to_id = ? AND dep_type = ?`

	// livePageRows placeholders (TestStagedQueries_MarksMatchThePage), bound to
	// the history keys of a page of nodes, the unused ones NULL.
	liveKeyMarks = `?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,` +
		`?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?`

	// The history of the tasks of a page of nodes, by task and oldest first (one
	// probe of idx_task_history_uid_ts per key).
	liveHistoryPageSQL = `SELECT entry_id, task_uid, ts, actor, origin, kind, field, old_value, new_value, event_id
		FROM task_history WHERE task_uid IN (` + liveKeyMarks + `) ORDER BY task_uid, ts, entry_id`

	// Which of the keys are the uid of a node after an id (the partial uid index,
	// which needs uid <> '' in the query). The term stands in the same literal
	// as the lookup, ahead of the placeholders, because TestPackageSQL_UIDLookups_CarryIndexTerm
	// reads each literal of a concatenation with a constant name on its own.
	liveUIDHeldAfterSQL = `SELECT DISTINCT uid FROM nodes WHERE uid <> '' AND uid IN (` + liveKeyMarks + `) AND id > ?`

	// Which of the keys are the id of a node without a uid after an id (primary key).
	liveIDHeldAfterSQL = `SELECT id FROM nodes WHERE id IN (` + liveKeyMarks + `) AND id > ? AND (uid IS NULL OR uid = '')`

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

	// Whether the store holds the acknowledgment row importInboxEvent writes for an
	// acknowledged inbox event: the agent_inbox_ack primary key (agent_id,
	// event_seq), event_seq being the rowid of the event (primary key lookup).
	liveInboxAckSQL = `SELECT 1 FROM agent_inbox_ack
		WHERE agent_id = ? AND event_seq = (SELECT rowid FROM sync_events WHERE event_id = ?)`

	// Whether the store holds a history entry with this event key (the partial
	// unique index idx_task_history_event, which needs event_id IS NOT NULL).
	liveHistoryEventSQL = `SELECT 1 FROM task_history WHERE task_uid = ? AND event_id = ? AND field = ? AND event_id IS NOT NULL`

	// The retention cutoff of a task, trimmed by this store (primary key).
	liveHistoryCutoffSQL = `SELECT cutoff_ts FROM history_retention_cutoff WHERE task_uid = ?`

	// Whether the store holds a node, an agent or a session (primary keys), to
	// count a row a replace deletes and writes once.
	liveNodeHasSQL = `SELECT 1 FROM nodes WHERE id = ?`

	liveAgentSQL = `SELECT 1 FROM agents WHERE agent_id = ?`

	liveSessionSQL = `SELECT 1 FROM sessions WHERE id = ?`

	// The history scratch table of the staging database (stage_hist), which holds
	// each distinct history entry of the file for the dry run. Empties it first.
	stagedHistClearSQL = `DELETE FROM stage_hist`

	// Records one entry by id; no row is added when the id is already there (the
	// unique id).
	stagedHistAddSQL = `INSERT OR IGNORE INTO stage_hist (id, evk, body) VALUES (?, ?, ?)`

	// The first copy of an entry id the file repeats (unique id).
	stagedHistFirstSQL = `SELECT body FROM stage_hist WHERE id = ?`

	// Marks an entry id the file repeats with other content (unique id).
	stagedHistBadSQL = `UPDATE stage_hist SET bad = 1 WHERE id = ?`

	// A page of the file's entries after a place, the ones not marked bad, in the
	// order they were recorded (the rowid).
	stagedHistPageSQL = `SELECT ord, body FROM stage_hist WHERE ord > ? AND bad = 0 ORDER BY ord LIMIT ?`

	// How many entries share an event key, and the smallest id (the covering
	// index stage_hist_evk).
	stagedHistGroupSQL = `SELECT COUNT(*), MIN(id) FROM stage_hist WHERE evk = ? AND bad = 0`

	// The other entries of an event key (the index stage_hist_evk).
	stagedHistGroupRestSQL = `SELECT body FROM stage_hist WHERE evk = ? AND bad = 0 AND id <> ?`

	// Row counts of the tables a replace clears: one pass over each.
	liveCountNodesSQL = `SELECT COUNT(*) FROM nodes`

	liveCountDepsSQL = `SELECT COUNT(*) FROM dependencies`

	liveCountAgentsSQL = `SELECT COUNT(*) FROM agents`

	liveCountSessionsSQL = `SELECT COUNT(*) FROM sessions`

	liveCountSequencesSQL = `SELECT COUNT(*) FROM sequences`
)
