// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/hyper-swe/mtix/internal/model"
)

type decisionRow struct {
	rowid          int64
	id, op, author string
	payload        []byte
}

// scanDecisions streams rows in journal order. Only the explicitly emitted ID can
// acquire local provenance, even if an older writer left a gap just before it.
func scanDecisions(ctx context.Context, tx *sql.Tx, now func() time.Time, localID string) (err error) {
	// Avoid loading large payloads for operations outside the decision protocol.
	rows, err := tx.QueryContext(ctx, `SELECT rowid,event_id,op_type,author_id,CASE WHEN op_type='comment' THEN payload END
	FROM sync_events WHERE rowid>(SELECT watermark_rowid FROM decision_index_meta WHERE id=1) ORDER BY rowid`)
	if err != nil {
		return fmt.Errorf("read decision journal gap: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close decision journal: %w", closeErr))
		}
	}()
	var last decisionRow
	for rows.Next() {
		if err = rows.Scan(&last.rowid, &last.id, &last.op, &last.author, &last.payload); err != nil {
			return fmt.Errorf("scan decision journal row: %w", err)
		}
		if err = last.project(ctx, tx, now, localID != "" && last.id == localID); err != nil {
			return fmt.Errorf("project journal row %d: %w", last.rowid, err)
		}
	}
	if err = rows.Err(); err != nil {
		return fmt.Errorf("iterate decision journal: %w", err)
	}
	if last.rowid == 0 {
		return nil
	}
	// Record the final row regardless of whether it was a decision.
	if _, err = tx.ExecContext(ctx, "UPDATE decision_index_meta SET watermark_rowid=?,watermark_event_id=? WHERE id=1", last.rowid, last.id); err != nil {
		return fmt.Errorf("advance decision watermark: %w", err)
	}
	return nil
}

func decisionTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

func (r decisionRow) project(ctx context.Context, tx *sql.Tx, now func() time.Time, local bool) error {
	var at string
	switch model.OpType(r.op) {
	case model.OpComment:
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(r.payload, &fields); err != nil {
			// Unreadable and non-object comments have no indexable decision.
			return nil
		}
		raw, ok := fields["decision"]
		if !ok {
			return nil
		}
		at = decisionTime(now())
		if err := r.projectDecision(ctx, tx, raw, fields["to"]); err != nil {
			return fmt.Errorf("project decision %s: %w", r.id, err)
		}
		if local {
			// Only the originating transaction can attest who wrote the comment.
			if _, err := tx.ExecContext(ctx, "INSERT INTO decision_local_writes VALUES(?,?,?)", r.id, r.author, at); err != nil {
				return fmt.Errorf("record local decision write %s: %w", r.id, err)
			}
		}
	case model.OpDelete:
		at = decisionTime(now())
	default:
		return nil
	}
	// Rebuilds and redeliveries preserve the original observation time.
	_, err := tx.ExecContext(ctx, "INSERT INTO decision_first_seen VALUES(?,?) ON CONFLICT(event_id) DO NOTHING", r.id, at)
	if err != nil {
		return fmt.Errorf("record first seen %s: %w", r.id, err)
	}
	return nil
}

func (r decisionRow) projectDecision(ctx context.Context, tx *sql.Tx, raw, recipient json.RawMessage) error {
	decoded, validation := decodeIndexedDecision(raw, r.author)
	if err := r.saveEvent(ctx, tx, decoded); err != nil {
		return fmt.Errorf("save decision event %s: %w", r.id, err)
	}
	if decoded.Payload.Kind != "request" {
		return nil
	}
	var to string
	if recipient != nil {
		if err := json.Unmarshal(recipient, &to); err != nil {
			validation = errors.Join(validation, err)
		}
	}
	return r.saveRequest(ctx, tx, to, decoded.Payload.DecisionRequest, validation)
}

func (r decisionRow) saveEvent(ctx context.Context, tx *sql.Tx, d model.DecodedDecision) error {
	target := d.Payload.Target
	if d.Payload.Kind == "request" {
		target = r.id
	}
	// Retain the envelope identity and canonical digest even before the request arrives.
	_, err := tx.ExecContext(ctx, `INSERT INTO decision_events(event_id,decision_id,kind,author,request_key,payload_sha256,journal_rowid)
	VALUES(?,?,?,?,?,?,?)`, r.id, nullableString(target), d.Payload.Kind, r.author, nullableString(d.Payload.RequestKey), nullableString(d.PayloadSHA256), r.rowid)
	if err != nil {
		return fmt.Errorf("insert decision event %s: %w", r.id, err)
	}
	return nil
}

func (r decisionRow) saveRequest(ctx context.Context, tx *sql.Tx, to string, request *model.DecisionRequest, validation error) error {
	state, reason := "open", ""
	if validation != nil {
		state, reason = "invalid", "malformed"
		if errors.Is(validation, model.ErrDecisionUnsupported) {
			reason = "unsupported"
		}
	}
	if request == nil {
		request = &model.DecisionRequest{}
	}
	digest := sha256.Sum256([]byte(r.id))
	// Seed each request independently. Echo resolution and other state transitions belong to the fold.
	// No reader uses decision_index.state: it records only the initial validation result.
	_, err := tx.ExecContext(ctx, `INSERT INTO decision_index(decision_id,short_id,asker,addressee,key,category,state,deadline,raised_at,invalid_reason)
	VALUES(?,?,?,?,?,?,?,?,?,?)`, r.id, fmt.Sprintf("d-%x", digest[:4]), r.author, to, nullableString(request.Key), nullableString(request.Category), state, nullableString(request.Deadline), decisionRaisedAt(r.id), nullableString(reason))
	if err != nil {
		return fmt.Errorf("insert decision card %s: %w", r.id, err)
	}
	if validation != nil {
		return nil
	}
	uids := append([]string{request.Ticket.UID}, request.Ticket.Ancestors...)
	for i, path := range request.Ticket.Paths {
		// Each immutable pair identifies a candidate card for a delete.
		if _, err := tx.ExecContext(ctx, "INSERT INTO decision_ticket_refs VALUES(?,?,?,?)", uids[i], path, r.id, i); err != nil {
			return fmt.Errorf("insert decision ticket ref %s: %w", r.id, err)
		}
	}
	return nil
}

func decisionRaisedAt(id string) any {
	u, err := uuid.Parse(id)
	if len(id) != 36 || err != nil || u.Version() != 7 || u.Variant() != uuid.RFC4122 {
		return nil
	}
	sec, nsec := u.Time().UnixTime()
	return eventTime(sec*1000 + nsec/1e6).Format("2006-01-02T15:04:05.000Z")
}

// decodeIndexedDecision preserves routing even when a non-I-JSON value has
// no canonical bytes. The event stays malformed and receives no digest.
func decodeIndexedDecision(raw json.RawMessage, author string) (model.DecodedDecision, error) {
	d, err := model.DecodeDecision(raw, author, false)
	if err == nil || d.PayloadSHA256 != "" {
		return d, err
	}
	var object map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber() // permit routing a malformed request with an overflowing extension
	if routeErr := decoder.Decode(&object); routeErr != nil {
		return d, errors.Join(err, routeErr)
	}
	d.Payload.Kind, _ = object["kind"].(string)
	d.Payload.Target, _ = object["target"].(string)
	d.Payload.RequestKey, _ = object["request_key"].(string)
	return d, err
}
