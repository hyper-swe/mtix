// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/hyper-swe/mtix/internal/model"
)

// integrityOK is what PRAGMA integrity_check answers for a sound database.
const integrityOK = "ok"

// ContentCheck is what VerifyContent read, before anybody judges it (MTIX-368).
type ContentCheck struct {
	// Integrity is the first line of PRAGMA integrity_check: "ok", or the damage.
	// When a read fails because the file is damaged, it is the text of that error.
	// It is empty for one node that was read, because the PRAGMA is not run then.
	Integrity string
	// TotalNodes counts the nodes whose hash was looked at.
	TotalNodes int
	// Mismatches are the nodes whose stored hash is not the hash of their content,
	// and those whose stored labels are no JSON list of strings, with or without
	// a hash.
	Mismatches []string
	// NoHash are the other nodes without a stored hash: nothing to compare with.
	NoHash []string
	// StoredHash is the stored hash of the one node asked for, "" for the board.
	StoredHash string
	// UIDReport names each shared uid with the recovery, "" when there is none.
	UIDReport string
	// Unfinished says why a damaged database could not be read to the end.
	Unfinished string
}

// VerifyContent compares stored content hashes with the content and looks for
// shared uids, in one read transaction (FR-3.7, MTIX-95.31.8, MTIX-368). With
// an empty id it covers every node that is not soft-deleted, without a limit,
// and runs PRAGMA integrity_check first. With an id it covers that node alone;
// an unknown or soft-deleted one is model.ErrNotFound. It writes nothing.
//
// Damage is a finding, not an error, also when SQLite reports it by failing the
// PRAGMA or a read: the failure goes into Unfinished (noteDamage). Every other
// failed read is an error, because then there is no answer.
func (s *Store) VerifyContent(ctx context.Context, id string) (check *ContentCheck, err error) {
	tx, err := s.readDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin content check: %w", err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			check, err = nil, errors.Join(err, fmt.Errorf("end content check: %w", rollbackErr))
		}
	}()

	check = &ContentCheck{}
	if err := s.readContentCheck(ctx, tx, id, check); err != nil && !noteDamage(ctx, check, err) {
		return nil, err
	}
	return check, nil
}

// noteDamage puts a failed read into check and returns true when the database
// is damaged: integrity_check has said so, or the error itself is SQLite's
// report of a damaged file. It returns false for every other failure, for a
// cancelled check, and for a node that does not exist, whatever its id says.
func noteDamage(ctx context.Context, check *ContentCheck, err error) bool {
	damaged := check.Integrity != "" && check.Integrity != integrityOK
	if ctx.Err() != nil || errors.Is(err, model.ErrNotFound) || (!damaged && !isCorruptionError(err)) {
		return false
	}
	if !damaged {
		check.Integrity = err.Error()
	}
	check.Unfinished = err.Error()
	return true
}

// readContentCheck fills in check: integrity_check for the whole board, then
// the hashes and the shared uids.
func (s *Store) readContentCheck(ctx context.Context, tx *sql.Tx, id string, check *ContentCheck) error {
	if id == "" {
		// Fixed structural diagnostic of SQLite; only its first line is kept.
		if err := tx.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&check.Integrity); err != nil {
			return fmt.Errorf("run integrity_check: %w", err)
		}
	}
	if err := s.compareContentHashes(ctx, tx, id, check); err != nil {
		return err
	}
	if id != "" && check.TotalNodes == 0 {
		return fmt.Errorf("node %s: %w", id, model.ErrNotFound)
	}
	dups, err := s.duplicateNodeUIDs(ctx, tx)
	if err != nil {
		return err
	}
	if id != "" {
		dups = slices.DeleteFunc(dups, func(d duplicateUID) bool { return !slices.Contains(d.ids, id) })
	}
	if len(dups) > 0 {
		check.UIDReport = duplicateUIDMessage(dups)
	}
	return nil
}

// contentCheckBoardSQL reads the fields that FR-3.7 hashes, with the stored hash,
// of every node that is not soft-deleted, in id order and without a limit.
const contentCheckBoardSQL = `SELECT id, title, COALESCE(description, ''), COALESCE(prompt, ''), COALESCE(acceptance, ''),
		        COALESCE(labels, ''), COALESCE(content_hash, '')
		 FROM nodes WHERE deleted_at IS NULL ORDER BY id`

// contentCheckNodeSQL reads the same columns of one node, unless it is
// soft-deleted.
const contentCheckNodeSQL = `SELECT id, title, COALESCE(description, ''), COALESCE(prompt, ''), COALESCE(acceptance, ''),
		        COALESCE(labels, ''), COALESCE(content_hash, '')
		 FROM nodes WHERE deleted_at IS NULL AND id = ?`

// compareContentHashes reads the content of one node, or of every node that is
// not soft-deleted, row by row, and compares its hash with the stored one.
func (s *Store) compareContentHashes(ctx context.Context, tx *sql.Tx, id string, check *ContentCheck) error {
	query, args := contentCheckBoardSQL, []any(nil)
	if id != "" {
		query, args = contentCheckNodeSQL, []any{id}
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("read content for the hash check: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			s.logger.Error("failed to close content check rows", "error", closeErr)
		}
	}()
	for rows.Next() {
		var nodeID, title, description, prompt, acceptance, labelsJSON, stored string
		if err := rows.Scan(&nodeID, &title, &description, &prompt, &acceptance, &labelsJSON, &stored); err != nil {
			return fmt.Errorf("read content for the hash check: %w", err)
		}
		check.TotalNodes++
		if id != "" {
			check.StoredHash = stored
		}
		labels, readable := hashedLabels(labelsJSON)
		switch {
		case readable && stored == "":
			check.NoHash = append(check.NoHash, nodeID)
		case readable && stored == model.ComputeContentHash(title, description, prompt, acceptance, labels):
		default:
			// Labels that cannot be read are not the labels that were hashed.
			check.Mismatches = append(check.Mismatches, nodeID)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read content for the hash check: %w", err)
	}
	return nil
}

// hashedLabels returns the labels of the stored JSON text, and false when that
// text is not a JSON list of strings. No text means no labels, like the empty
// list. JSON null, alone or in the list, is no such text: json.Unmarshal takes
// it without an error, and mtix never writes it.
func hashedLabels(stored string) ([]string, bool) {
	if stored == "" {
		return nil, true
	}
	var list []*string
	if err := json.Unmarshal([]byte(stored), &list); err != nil || list == nil {
		return nil, false
	}
	labels := make([]string, 0, len(list))
	for _, label := range list {
		if label == nil {
			return nil, false
		}
		labels = append(labels, *label)
	}
	return labels, true
}
