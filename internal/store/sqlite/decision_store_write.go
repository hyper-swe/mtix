// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/sync/clock"
)

// DecisionCommentBuild is what a write's Build callback receives inside the
// write transaction: the A12 ticket snapshot (raise only), the held journal
// deletes that name the ticket or one of its ancestors (raise only, ADR-008
// section 3.5) and the new event id.
type DecisionCommentBuild struct {
	Ticket  model.DecisionTicket
	Deletes []DecisionDeleteFact
	EventID string
}

// DecisionCommentBuilt is the callback result. A non-empty Existing means an
// identity-of-content no-op: nothing is stored.
type DecisionCommentBuilt struct {
	Payload  []byte
	Body     string
	Existing string
}

// DecisionCommentWrite describes one decision comment. TicketID names the
// ticket for a raise; Target names the request for every other kind. Build
// runs inside the transaction and must not call the store.
type DecisionCommentWrite struct {
	CheckRequest                 func(author, node, body string) error
	TicketID, Target, Author, To string
	Hop                          int64
	AckAgent, AckEvent           string
	Build                        func(DecisionCommentBuild) (DecisionCommentBuilt, error)
	// Fence, when set, refuses the write with ErrDecisionFenceMoved if the
	// caller's lookups are stale (MTIX-219.46).
	Fence *DecisionFence
	// RequestSHA256 is the canonical digest of the request the caller loaded
	// and validated. An answer is refused without it (MTIX-219.54).
	RequestSHA256 string
}

// DecisionCommentResult names the stored (or already existing) event.
type DecisionCommentResult struct {
	EventID  string
	Existing bool
}

// decisionCommentPayload is an addressed comment that also carries the wire
// `decision` member (ADR-008 section 3.2).
type decisionCommentPayload struct {
	Annotation *model.CommentAnnotationState `json:"annotation,omitempty"`
	AuthorID   string                        `json:"author_id"`
	Body       string                        `json:"body"`
	To         string                        `json:"to,omitempty"`
	Hop        int64                         `json:"hop,omitempty"`
	Decision   json.RawMessage               `json:"decision"`
}

// WriteDecisionComment stores one decision comment, its annotation, its local
// write fact (recorded by the projector) and the optional inbox ack in one
// write transaction.
func (s *Store) WriteDecisionComment(ctx context.Context, w DecisionCommentWrite) (DecisionCommentResult, error) {
	node := w.TicketID
	if node == "" {
		err := s.readDB.QueryRowContext(ctx, `SELECT node_id FROM sync_events WHERE event_id = ?`, w.Target).Scan(&node)
		if errors.Is(err, sql.ErrNoRows) && w.RequestSHA256 != "" {
			return DecisionCommentResult{}, ErrDecisionRequestChanged
		}
		if errors.Is(err, sql.ErrNoRows) {
			return DecisionCommentResult{}, fmt.Errorf("decision %q: %w", w.Target, model.ErrNotFound)
		}
		if err != nil {
			return DecisionCommentResult{}, fmt.Errorf("resolve decision ticket: %w", err)
		}
	}
	var res DecisionCommentResult
	err := s.withHistoryTx(ctx, historyScope{id: node}, func(tx *sql.Tx) error {
		var err error
		res, err = s.writeDecisionTx(ctx, tx, node, w)
		return err
	})
	return res, err
}

// checkConfirmedRequest compares the selected request in the write snapshot.
func checkConfirmedRequest(ctx context.Context, tx *sql.Tx, node string, w DecisionCommentWrite) error {
	if w.CheckRequest == nil {
		return nil
	}
	var author, path, body string
	err := tx.QueryRowContext(ctx, "SELECT author_id, node_id, payload FROM sync_events WHERE event_id=?", w.Target).Scan(&author, &path, &body)
	if err != nil {
		return fmt.Errorf("look again: read confirmed request: %w", err)
	}
	if path != node {
		return errors.New("decision ticket changed; look again before answering")
	}
	return w.CheckRequest(author, path, body)
}

// checkAnsweredRequest checks the validated request first: a changed decision
// object is a conflict, also for a confirmed answer. The confirmation then
// catches a change outside that object (comment text, asker or ticket).
func checkAnsweredRequest(ctx context.Context, tx *sql.Tx, node string, w DecisionCommentWrite) error {
	if err := checkProvenRequest(ctx, tx, w); err != nil {
		return err
	}
	return checkConfirmedRequest(ctx, tx, node, w)
}

func (s *Store) writeDecisionTx(ctx context.Context, tx *sql.Tx, node string, w DecisionCommentWrite) (DecisionCommentResult, error) {
	if err := checkAnsweredRequest(ctx, tx, node, w); err != nil {
		return DecisionCommentResult{}, err
	}
	var b DecisionCommentBuild
	if err := checkDecisionFence(ctx, tx, w.Fence); err != nil {
		return DecisionCommentResult{}, err
	}
	var err error
	if w.TicketID != "" {
		if b.Ticket, err = DeriveDecisionTicket(ctx, tx, w.TicketID); err != nil {
			return DecisionCommentResult{}, err
		}
		if b.Deletes, err = heldTicketDeletes(ctx, tx, b.Ticket); err != nil {
			return DecisionCommentResult{}, err
		}
	}
	if b.EventID, err = clock.NewEventID(); err != nil {
		return DecisionCommentResult{}, fmt.Errorf("new decision event id: %w", err)
	}
	built, err := w.Build(b)
	if err != nil {
		return DecisionCommentResult{}, err
	}
	if built.Existing != "" {
		return DecisionCommentResult{EventID: built.Existing, Existing: true}, nil
	}
	written, err := writtenDecision(built.Payload, w)
	if err != nil {
		return DecisionCommentResult{}, err
	}
	now := s.clock().UTC()
	if err := appendDecisionAnnotation(ctx, tx, node, model.Annotation{ID: b.EventID, Author: w.Author, Text: built.Body, CreatedAt: now, Addressee: w.To, Hop: w.Hop}); err != nil {
		return DecisionCommentResult{}, err
	}
	payload := decisionCommentPayload{
		Annotation: &model.CommentAnnotationState{ID: b.EventID, CreatedAt: now, Addressee: w.To},
		AuthorID:   w.Author, Body: built.Body, To: w.To, Hop: addressedStoredHop(w.To, w.Hop), Decision: built.Payload,
	}
	if err := s.emitPayload(ctx, tx, emitParams{NodeID: node, ProjectCode: projectPrefixFromNodeID(node), OpType: model.OpComment, Author: w.Author, EventID: b.EventID}, payload); err != nil {
		return DecisionCommentResult{}, err
	}
	if err := storeDecisionProof(ctx, tx, b.EventID, written, w.RequestSHA256); err != nil {
		return DecisionCommentResult{}, err
	}
	if err := s.ackDecisionRequest(ctx, tx, w); err != nil {
		return DecisionCommentResult{}, err
	}
	return DecisionCommentResult{EventID: b.EventID}, nil
}

// appendDecisionAnnotation appends the comment to the node's annotations so it
// reads like any other comment (the same array mutateAnnotations maintains).
func appendDecisionAnnotation(ctx context.Context, tx *sql.Tx, node string, a model.Annotation) error {
	var prev sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT annotations FROM nodes WHERE id = ? AND deleted_at IS NULL`, node).Scan(&prev)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("node %s: %w", node, model.ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("read annotations for %s: %w", node, err)
	}
	var current []model.Annotation
	if prev.Valid && prev.String != "" {
		if err = json.Unmarshal([]byte(prev.String), &current); err != nil {
			return fmt.Errorf("decode annotations for %s: %w", node, err)
		}
	}
	data, err := json.Marshal(model.SortAnnotations(append(current, a)))
	if err != nil {
		return fmt.Errorf("marshal annotations for %s: %w", node, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE nodes SET annotations = ? WHERE id = ? AND deleted_at IS NULL`, string(data), node); err != nil {
		return fmt.Errorf("set annotations for %s: %w", node, err)
	}
	return nil
}

// ackDecisionRequest acknowledges the request in the answerer's own inbox, in
// the same transaction, when the request was addressed to that agent.
func (s *Store) ackDecisionRequest(ctx context.Context, tx *sql.Tx, w DecisionCommentWrite) error {
	if w.AckAgent == "" || w.AckEvent == "" {
		return nil
	}
	var seq int64
	err := tx.QueryRowContext(ctx, `SELECT rowid FROM sync_events WHERE event_id = ? AND op_type = 'comment'
		AND json_valid(payload) AND json_extract(payload, '$.to') = ?`, w.AckEvent, w.AckAgent).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // no inbox entry for this agent
	}
	if err != nil {
		return fmt.Errorf("find request inbox entry: %w", err)
	}
	return s.writeInboxAcknowledgement(ctx, tx, w.AckAgent, seq, false)
}

// RecordDecisionAck stores one local acknowledgement (latest time wins).
func (s *Store) RecordDecisionAck(ctx context.Context, id, by, kind string, at time.Time, fence *DecisionFence) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if err := checkDecisionFence(ctx, tx, fence); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO decision_acks(decision_id, by_author, kind, acked_at) VALUES(?,?,?,?)
			ON CONFLICT(decision_id, by_author, kind) DO UPDATE SET acked_at = excluded.acked_at`, id, by, kind, decisionTime(at)); err != nil {
			return fmt.Errorf("record decision ack: %w", err)
		}
		return nil
	})
}
