// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

// The proof of a local write (ADR-008 section 3.3, MTIX-219.54). No path
// deletes, replaces or fills in a row later.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hyper-swe/mtix/internal/model"
)

// ErrDecisionRequestChanged refuses an answer whose request is absent,
// unusable or no longer the one the caller validated.
var ErrDecisionRequestChanged = fmt.Errorf("decision request changed: %w", model.ErrConflict)

// DecisionProofFact is one row of decision_local_proofs; a NULL reads as "".
type DecisionProofFact struct{ DecisionSHA256, RequestSHA256 string }

const decisionProofDDL = `
-- What was written here, for answers also what was answered; never rebuilt.
CREATE TABLE IF NOT EXISTS decision_local_proofs (
    event_id TEXT PRIMARY KEY NOT NULL,
    decision_sha256 TEXT,
    request_sha256 TEXT
);
`

// addDecisionProofTable adds the table to a store whose decision index is
// already installed, without a schema version bump and without backfill.
func addDecisionProofTable(ctx context.Context, tx *sql.Tx) error {
	installed, err := tableExists(ctx, tx, "decision_index_meta")
	if err != nil || !installed {
		return err
	}
	if _, err := tx.ExecContext(ctx, decisionProofDDL); err != nil {
		return fmt.Errorf("add decision proof table: %w", err)
	}
	return nil
}

// errDecisionProofsLost reports a table that went missing on a writable store.
var errDecisionProofsLost = errors.New("table decision_local_proofs is missing; a new open of the board adds it empty")

// requireDecisionProofs refuses to go on when the table was lost.
func requireDecisionProofs(ctx context.Context, tx *sql.Tx) error {
	present, err := tableExists(ctx, tx, "decision_local_proofs")
	if err == nil && !present {
		err = errDecisionProofsLost
	}
	return err
}

// decisionMembers picks the recipient and the decision object of a comment by
// their exact member names, as the projector does.
func decisionMembers(payload string) (to string, decision json.RawMessage, ok bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(payload), &fields) != nil || len(fields["decision"]) == 0 {
		return "", nil, false
	}
	if raw, found := fields["to"]; found && json.Unmarshal(raw, &to) != nil {
		return "", nil, false
	}
	return to, fields["decision"], true
}

// checkProvenRequest reads the answered request again inside the write
// transaction and compares it with the one the caller validated.
func checkProvenRequest(ctx context.Context, tx *sql.Tx, w DecisionCommentWrite) error {
	if w.RequestSHA256 == "" {
		return nil
	}
	var author, payload string
	err := tx.QueryRowContext(ctx, "SELECT author_id, payload FROM sync_events WHERE event_id=?", w.Target).Scan(&author, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDecisionRequestChanged
	}
	if err != nil {
		return fmt.Errorf("read answered request: %w", err)
	}
	_, raw, ok := decisionMembers(payload)
	if !ok {
		return ErrDecisionRequestChanged
	}
	d, err := model.DecodeDecision(raw, author, false)
	if err != nil || d.PayloadSHA256 != w.RequestSHA256 {
		return ErrDecisionRequestChanged
	}
	return nil
}

// writtenDecision is the digest of the decision about to be stored. It refuses
// an answer that names no validated request.
func writtenDecision(raw []byte, w DecisionCommentWrite) (string, error) {
	d, err := model.DecodeDecision(raw, w.Author, false)
	if d.Payload.Kind == "answer" && w.RequestSHA256 == "" {
		return "", fmt.Errorf("answer without a validated request: %w", model.ErrInvalidInput)
	}
	if err != nil {
		return "", nil // no usable digest: the event is never confirmed
	}
	return d.PayloadSHA256, nil
}

// storeDecisionProof records the proof in the write transaction. It does not
// create the table: opening the store for writing or installing the index does,
// so a table that is gone here was lost, and the write fails.
func storeDecisionProof(ctx context.Context, tx *sql.Tx, id, decision, request string) error {
	if _, err := tx.ExecContext(ctx, "INSERT INTO decision_local_proofs VALUES(?,?,?)",
		id, nullableString(decision), nullableString(request)); err != nil {
		return fmt.Errorf("record decision proof %s: %w", id, err)
	}
	return nil
}

// readDecisionProofs loads the proofs in the snapshot of the card. A store
// opened read-only cannot get the table, so there a missing table means no
// proofs. On a writable store it is a read error, never "not confirmed".
func readDecisionProofs(ctx context.Context, tx *sql.Tx, readOnly bool, j *DecisionJournal) error {
	present, err := tableExists(ctx, tx, "decision_local_proofs")
	if err != nil {
		return err
	}
	if !present {
		if readOnly {
			return nil
		}
		return fmt.Errorf("read local proof: %w", errDecisionProofsLost)
	}
	for _, e := range j.Events {
		var decision, request sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT decision_sha256, request_sha256 FROM decision_local_proofs WHERE event_id = ?`,
			e.EventID).Scan(&decision, &request)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read local proof: %w", err)
		}
		j.LocalProofs[e.EventID] = DecisionProofFact{DecisionSHA256: decision.String, RequestSHA256: request.String}
	}
	return nil
}
