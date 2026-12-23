// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// AddressedComment is one addressed comment event, the input of the legacy
// DECISION NEEDED: scan (ADR-008 section 10).
type AddressedComment struct {
	EventID, NodeID, Author, To, Body string
	At                                time.Time // wall_clock_ts
	HasDecision                       bool      // the payload carries a decision key
}

// addressedCommentsSQL reads addressed comment events written at or after a
// wall clock, in the journal's comment order (wall_clock_ts, event_id). A
// comment on a ticket that a journal delete names is left out (see
// MTIX-219.22, like structured cards in ADR-008 section 3.4): the delete is
// matched by uid, and by path (its payload path, else its node id) only when
// either event has no uid. A cascade delete writes one event per descendant,
// so descendants match on their own.
const addressedCommentsSQL = `
	SELECT e.event_id, e.node_id, e.author_id, e.payload, e.wall_clock_ts
	  FROM sync_events e
	 WHERE e.op_type = 'comment'
	   AND json_valid(e.payload)
	   AND COALESCE(json_extract(e.payload, '$.to'), '') <> ''
	   AND e.wall_clock_ts >= ?
	   AND NOT EXISTS (SELECT 1 FROM sync_events d WHERE d.op_type = 'delete'
	       AND CASE WHEN COALESCE(d.uid, '') <> '' AND COALESCE(e.uid, '') <> '' THEN d.uid = e.uid
	           ELSE COALESCE(CASE WHEN json_valid(d.payload) THEN json_extract(d.payload, '$.path') END, d.node_id) = e.node_id END)
	 ORDER BY e.wall_clock_ts, e.event_id`

// AddressedCommentsSince returns the addressed comment events written at or
// after since, except those on deleted tickets. A decision comment is returned with HasDecision set, by the
// same rule as the decision journal reader (a present decision key).
func (s *Store) AddressedCommentsSince(ctx context.Context, since time.Time) ([]AddressedComment, error) {
	rctx, release, err := detachedRead(ctx)
	if err != nil {
		return nil, fmt.Errorf("addressed comments: %w", err)
	}
	defer release()
	rows, err := s.readDB.QueryContext(rctx, addressedCommentsSQL, since.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("addressed comments: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []AddressedComment
	for rows.Next() {
		var c AddressedComment
		var payload string
		var ms int64
		if err := rows.Scan(&c.EventID, &c.NodeID, &c.Author, &payload, &ms); err != nil {
			return nil, fmt.Errorf("scan addressed comment: %w", err)
		}
		var p struct {
			AuthorID string          `json:"author_id"`
			Body     string          `json:"body"`
			To       string          `json:"to"`
			Decision json.RawMessage `json:"decision"`
		}
		if json.Unmarshal([]byte(payload), &p) != nil {
			continue // $.to matched but the payload is not a comment object
		}
		if p.AuthorID != "" {
			c.Author = p.AuthorID
		}
		c.Body, c.To, c.HasDecision = p.Body, p.To, len(p.Decision) > 0
		c.At = eventTime(ms)
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read addressed comments: %w", err)
	}
	return out, nil
}

// PlainReplyAt reads only the latest reciprocal plain comment time. A new
// ticket at the same path cannot supply a reply to an older ticket.
func (s *Store) PlainReplyAt(ctx context.Context, id string) (*time.Time, error) {
	const query = `SELECT max(e.wall_clock_ts) FROM sync_events r
JOIN sync_events e ON e.node_id=r.node_id AND e.op_type='comment'
WHERE r.event_id=? AND json_valid(e.payload) AND json_valid(r.payload)
AND (e.uid=r.uid OR COALESCE(e.uid,'')='' OR COALESCE(r.uid,'')='')
AND (e.wall_clock_ts,e.event_id)>(r.wall_clock_ts,r.event_id)
AND e.author_id=json_extract(r.payload,'$.to')
AND json_extract(e.payload,'$.to')=r.author_id
AND json_type(e.payload,'$.decision') IS NULL`
	var at sql.NullInt64
	if err := s.readDB.QueryRowContext(ctx, query, id).Scan(&at); err != nil {
		return nil, fmt.Errorf("read possible plain reply: %w", err)
	}
	if !at.Valid {
		return nil, nil
	}
	t := eventTime(at.Int64)
	if t.Year() < 0 || t.Year() > 9999 {
		return nil, nil
	}
	return &t, nil
}
