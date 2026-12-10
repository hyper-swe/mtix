// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/hyper-swe/mtix/internal/model"
)

// heldTicketDeletes returns the journal deletes that can name the ticket or one
// of its ancestors, by uid or by path (ADR-008 section 3.5). The service applies
// the predicate to them, so a raise on a deleted ticket is refused in the same
// transaction that derives the snapshot. Data access only: no rule lives here.
func heldTicketDeletes(ctx context.Context, tx *sql.Tx, ticket model.DecisionTicket) (out []DecisionDeleteFact, err error) {
	uids, err := hexIDList(append([]string{ticket.UID}, ticket.Ancestors...))
	if err != nil {
		return nil, err
	}
	paths, err := hexIDList(ticket.Paths)
	if err != nil {
		return nil, err
	}
	// Delete events whose uid or immutable path names the ticket chain. Legacy
	// payloads carry no path, so the envelope node id stands in for it.
	rows, err := tx.QueryContext(ctx, `SELECT COALESCE(uid,''), node_id,
			CASE WHEN json_valid(payload) THEN json_extract(payload,'$.path') END,
			CASE WHEN json_valid(payload) THEN json_type(payload,'$.cascade') IS 'true' ELSE 0 END
		FROM sync_events WHERE op_type='delete'
		  AND ((COALESCE(uid,'') <> '' AND uid IN (SELECT CAST(unhex(value) AS TEXT) FROM json_each(?1)))
		    OR COALESCE(CASE WHEN json_valid(payload) THEN json_extract(payload,'$.path') END, node_id)
		       IN (SELECT CAST(unhex(value) AS TEXT) FROM json_each(?2)))`, uids, paths)
	if err != nil {
		return nil, fmt.Errorf("query held ticket deletes: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close held ticket deletes: %w", closeErr)
		}
	}()
	for rows.Next() {
		var d DecisionDeleteFact
		var path sql.NullString
		if err := rows.Scan(&d.UID, &d.NodeID, &path, &d.Cascade); err != nil {
			return nil, fmt.Errorf("read held ticket delete: %w", err)
		}
		if path.Valid {
			p := path.String
			d.Path = &p
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate held ticket deletes: %w", err)
	}
	return out, nil
}
