// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
)

// ReadRelayJournalEvents returns the journal rows of eventIDs in journal
// order, for the release run the publisher is about to append or to verify
// (MTIX-112.17.16.37.2). An id the journal does not hold is left out.
func (s *Store) ReadRelayJournalEvents(ctx context.Context, eventIDs []string) ([]RelayJournalEvent, error) {
	if len(eventIDs) == 0 {
		return nil, nil
	}
	ids, err := hexIDList(eventIDs)
	if err != nil {
		return nil, fmt.Errorf("read relay journal events: %w", err)
	}
	// The named rows through the event_id primary key, in journal order.
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT rowid, event_id, project_prefix, node_id, op_type, payload,
		       wall_clock_ts, lamport_clock, vector_clock,
		       author_id, author_machine_hash, uid
		FROM sync_events
		WHERE event_id IN (SELECT CAST(unhex(value) AS TEXT) FROM json_each(?))
		ORDER BY rowid ASC`, ids)
	if err != nil {
		return nil, fmt.Errorf("read relay journal events: %w", err)
	}
	return scanRelayJournal(rows, len(eventIDs))
}

// scanRelayJournal reads journal rows in the column order of
// ReadRelayJournalSince and closes rows.
func scanRelayJournal(rows *sql.Rows, capHint int) ([]RelayJournalEvent, error) {
	defer func() { _ = rows.Close() }()
	out := make([]RelayJournalEvent, 0, capHint)
	for rows.Next() {
		var rec RelayJournalEvent
		var opType, payload, vc string
		var uid sql.NullString
		if scanErr := rows.Scan(
			&rec.Seq, &rec.Event.EventID, &rec.Event.ProjectPrefix, &rec.Event.NodeID,
			&opType, &payload, &rec.Event.WallClockTS, &rec.Event.LamportClock, &vc,
			&rec.Event.AuthorID, &rec.Event.AuthorMachineHash, &uid,
		); scanErr != nil {
			return nil, fmt.Errorf("scan relay journal row: %w", scanErr)
		}
		rec.Event.OpType = model.OpType(opType)
		rec.Event.Payload = json.RawMessage(payload)
		rec.Event.UID = uid.String
		if err := json.Unmarshal([]byte(vc), &rec.Event.VectorClock); err != nil {
			return nil, fmt.Errorf("decode vector clock for %s: %w", format.EventID(rec.Event.EventID), err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read relay journal: %w", err)
	}
	return out, nil
}
