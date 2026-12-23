// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// decisionScopeIDs selects the requests in the ADR-008 scope of request ?1:
// the same asker and the same key, or, for a keyless request, the same asker,
// no key and the same ticket uid. Supersession edges and the open-request key
// conflict only ever join requests of one scope (section 3.4 rule 4), so the
// fold of the scope gives every member the card the whole journal gives it.
// The set is bounded by one asker's requests under one key or on one ticket.
// Read the decoded projection: JSON path extraction can use the first
// duplicate member instead of the last one retained during ingestion.
const decisionScopeIDs = `(SELECT d.decision_id AS event_id FROM decision_index r
	JOIN decision_index d ON d.asker = r.asker AND d.key IS r.key
	WHERE r.decision_id = ?1 AND (r.key IS NOT NULL OR EXISTS (
		SELECT 1 FROM decision_ticket_refs a JOIN decision_ticket_refs b ON b.ref_uid = a.ref_uid
		WHERE a.decision_id = r.decision_id AND a.idx = 0
		  AND b.decision_id = d.decision_id AND b.idx = 0)))`

// decisionScopeEventsSQL selects the scope's requests and every event that
// targets one of them, in journal order. One IN over a UNION keeps every step
// an index search (pinned by TestDecisionScopeQueries_UseIndexes).
const decisionScopeEventsSQL = `SELECT e.event_id, e.author_id, e.payload, fs.seen_at FROM sync_events e
 LEFT JOIN decision_first_seen fs ON fs.event_id = e.event_id
	WHERE e.event_id IN (SELECT event_id FROM ` + decisionScopeIDs + `
	   UNION SELECT event_id FROM decision_events WHERE decision_id IN ` + decisionScopeIDs + `)
	ORDER BY e.rowid`

// decisionDeletesHead and decisionDeletesMid frame the delete query; the chain
// and the scope variants differ only in the condition on decision_id.
const decisionDeletesHead = `SELECT e.event_id, COALESCE(e.uid,''), e.node_id, e.payload FROM sync_events e
		WHERE e.op_type = 'delete'
		  AND (e.uid IN (SELECT ref_uid FROM decision_ticket_refs WHERE ref_uid <> '' AND `
const decisionDeletesMid = `)
		       OR COALESCE(CASE WHEN json_valid(e.payload) THEN json_extract(e.payload,'$.path') END, e.node_id)
		          IN (SELECT ref_path FROM decision_ticket_refs WHERE `

// decisionChainDeletesSQL reads the deletes of the request's chain (the
// request and its direct superseders), unchanged from before MTIX-219.41.
const decisionChainDeletesSQL = decisionDeletesHead + decisionChainIDs + decisionDeletesMid + decisionChainIDs + `))`

// decisionScopeDeletesSQL reads the deletes of the tickets of the scope's requests.
const decisionScopeDeletesSQL = decisionDeletesHead + `decision_id IN ` + decisionScopeIDs + decisionDeletesMid +
	`decision_id IN ` + decisionScopeIDs + `))`

// readDecisionScope loads, for the fold only, the rest of the request's scope
// (MTIX-219.41): its other requests, the events that target them and the
// deletes of their tickets. Without them a supersede cycle longer than two was
// folded as an outside supersession, and an unrelated open request under the
// same key was missed. Events already in j.Events are not repeated; nothing
// here changes the events or delete time the card shows.
func readDecisionScope(ctx context.Context, tx *sql.Tx, j *DecisionJournal) error {
	have := make(map[string]bool, len(j.Events))
	for _, e := range j.Events {
		have[e.EventID] = true
	}
	rows, err := tx.QueryContext(ctx, decisionScopeEventsSQL, j.ID)
	if err != nil {
		return fmt.Errorf("read decision scope: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var e DecisionJournalEvent
		var payload string
		var seen sql.NullString
		if scanErr := rows.Scan(&e.EventID, &e.Author, &payload, &seen); scanErr != nil {
			return fmt.Errorf("scan decision scope event: %w", scanErr)
		}
		var body struct {
			To       string          `json:"to"`
			Decision json.RawMessage `json:"decision"`
		}
		if have[e.EventID] || json.Unmarshal([]byte(payload), &body) != nil || len(body.Decision) == 0 {
			continue
		}
		e.To, e.Decision = body.To, body.Decision
		j.Scope = append(j.Scope, e)
		if seen.Valid {
			at, parseErr := parseDecisionTime(seen.String)
			if parseErr != nil {
				return fmt.Errorf("read scope first seen: %w", parseErr)
			}
			j.FirstSeen[e.EventID] = at
		}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read decision scope: %w", rowsErr)
	}
	j.ScopeDeletes, _, err = queryDecisionDeletes(ctx, tx, decisionScopeDeletesSQL, j.ID)
	return err
}

// queryDecisionDeletes runs one of the delete queries above for request id and
// returns the delete facts and their event ids.
func queryDecisionDeletes(ctx context.Context, tx *sql.Tx, query, id string) ([]DecisionDeleteFact, []string, error) {
	rows, err := tx.QueryContext(ctx, query, id)
	if err != nil {
		return nil, nil, fmt.Errorf("read decision deletes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var deletes []DecisionDeleteFact
	var ids []string
	for rows.Next() {
		var eventID, payload string
		var d DecisionDeleteFact
		if err := rows.Scan(&eventID, &d.UID, &d.NodeID, &payload); err != nil {
			return nil, nil, fmt.Errorf("scan decision delete: %w", err)
		}
		var p struct {
			Path    *string `json:"path"`
			Cascade bool    `json:"cascade"`
		}
		if json.Unmarshal([]byte(payload), &p) == nil {
			d.Path, d.Cascade = p.Path, p.Cascade
		}
		deletes = append(deletes, d)
		ids = append(ids, eventID)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read decision deletes: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, nil, fmt.Errorf("close decision deletes: %w", err)
	}
	return deletes, ids, nil
}
