// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
)

// ErrDecisionAmbiguous reports a decision reference that matches several requests.
var ErrDecisionAmbiguous = fmt.Errorf("decision reference is ambiguous: %w", model.ErrInvalidInput)

// DecisionJournalEvent is one stored decision comment. Author is the sync
// envelope author, the only identity for decisions (ADR-008 ruling 2026-11-21).
type DecisionJournalEvent struct {
	EventID, Author, To string
	Row                 int64 // journal row on this replica; history paging only
	Decision            json.RawMessage
}

// DecisionDeleteFact is the stored fact of one journal delete (ADR-008 section 3.5).
type DecisionDeleteFact struct {
	UID, NodeID string
	Path        *string
	Cascade     bool
	// EventID and Author (the envelope author) are read for a card, for display
	// only (MTIX-219.23); a raise leaves them empty.
	EventID, Author string
	Row             int64 // journal row on this replica; history paging only
}

// DecisionAckRow is one local acknowledgement.
type DecisionAckRow struct {
	By, Kind string
	At       time.Time
}

// DecisionJournal is everything the service folds for one request: the
// request first, then every event naming it, plus local presentation facts.
type DecisionJournal struct {
	RequestBody   string // original comment payload for the write-time check
	NodeID        string
	ID            string
	Events        []DecisionJournalEvent
	Deletes       []DecisionDeleteFact
	Scope         []DecisionJournalEvent
	ScopeDeletes  []DecisionDeleteFact
	Acks          []DecisionAckRow
	LocalWrites   map[string]string
	LocalProofs   map[string]DecisionProofFact // event id -> proof (MTIX-219.54)
	FirstSeen     map[string]time.Time
	DeleteSeen    *time.Time
	BaselineAt    *time.Time
	Rebuilding    bool
	TicketMissing bool
}

// DecisionKeyRow is a stored event found by (author, request_key).
// DecisionID is the request the event belongs to (its own id for a request).
type DecisionKeyRow struct{ EventID, Kind, PayloadSHA256, DecisionID string }

func parseDecisionTime(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse decision time %q: %w", s, err)
	}
	return t.UTC(), nil
}

// maxDecisionCandidates bounds the candidates an ambiguous reference lists.
const maxDecisionCandidates = 5

// DecisionAmbiguousError is ErrDecisionAmbiguous plus candidate labels.
// ShortIDs contains full event ids where a short id cannot distinguish cards.
type DecisionAmbiguousError struct{ ShortIDs []string }

func (e *DecisionAmbiguousError) Error() string {
	return ErrDecisionAmbiguous.Error() + ": " + strings.Join(e.ShortIDs, ", ")
}

// Unwrap makes errors.Is(err, ErrDecisionAmbiguous) and
// errors.Is(err, model.ErrInvalidInput) true.
func (e *DecisionAmbiguousError) Unwrap() error { return ErrDecisionAmbiguous }

// CheckDecisionRead prevents an empty or incomplete index from looking
// authoritative. Recheck pending work in case another process repaired it.
func (s *Store) CheckDecisionRead(ctx context.Context) error {
	if !s.decisions.pending.Load() {
		return nil
	}
	behind, err := s.decisionIndexBehind(ctx)
	if err != nil {
		return err
	}
	if behind {
		return errors.New("decision index is stale; run mtix decisions reindex")
	}
	s.decisions.pending.Store(false)
	return nil
}

// ResolveDecisionRef maps a full id, a short id (d-xxxxxxxx), an id prefix of
// at least 8 characters or a short-id prefix (d- and at least one more
// character) to one request id. Only an exact full event id always wins.
func (s *Store) ResolveDecisionRef(ctx context.Context, ref string) (string, error) {
	// substr avoids LIKE wildcards in a user-supplied prefix.
	rows, err := s.readDB.QueryContext(ctx, `SELECT decision_id, short_id FROM decision_index
		WHERE decision_id = ?1 OR short_id = ?1
		   OR (length(?1) >= 8 AND substr(decision_id, 1, length(?1)) = ?1)
		   OR (length(?1) >= 3 AND substr(?1, 1, 2) = 'd-' AND substr(short_id, 1, length(?1)) = ?1)
		ORDER BY (decision_id = ?1) DESC, (short_id = ?1) DESC, decision_id
		LIMIT ?2`, ref, maxDecisionCandidates+1)
	if err != nil {
		return "", s.decisionReadErr("resolve decision", err)
	}
	defer func() { _ = rows.Close() }()
	var ids, shorts []string
	for rows.Next() {
		var id, short string
		if err := rows.Scan(&id, &short); err != nil {
			return "", fmt.Errorf("scan decision id: %w", err)
		}
		ids, shorts = append(ids, id), append(shorts, short)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("resolve decision: %w", err)
	}
	switch len(ids) {
	case 0:
		return "", fmt.Errorf("decision %q: %w", ref, model.ErrNotFound)
	case 1:
		return ids[0], nil
	}
	if ids[0] == ref || (shorts[0] == ref && shorts[1] != ref) {
		return ids[0], nil
	}
	// An unseen candidate may share any of the visible labels.
	if len(ids) > maxDecisionCandidates {
		return "", &DecisionAmbiguousError{ShortIDs: ids[:maxDecisionCandidates]}
	}
	counts := make(map[string]int)
	for _, label := range shorts {
		counts[label]++
	}
	for i, label := range shorts {
		if counts[label] > 1 {
			shorts[i] = ids[i]
		}
	}
	return "", &DecisionAmbiguousError{ShortIDs: shorts}
}

// decisionReadErr hides the missing-table case of a store that has no decisions
// yet: a lookup of one decision reports not found.
func (s *Store) decisionReadErr(what string, err error) error {
	if s.decisionSchemaMissing(context.Background()) {
		return fmt.Errorf("%s: %w", what, model.ErrNotFound)
	}
	return fmt.Errorf("%s: %w", what, err)
}

// decisionSetReadErr reads the missing-table case of a store that has no
// decisions yet as an empty set: a list, key or count read returns nothing and
// no error (MTIX-219.43). The schema itself still waits for the first write.
func (s *Store) decisionSetReadErr(ctx context.Context, what string, err error) error {
	if s.decisionSchemaMissing(ctx) {
		return nil
	}
	return fmt.Errorf("%s: %w", what, err)
}

// decisionEventsSQL selects the request, every event that targets it and every
// request whose supersedes names it, request first, then journal order.
const decisionEventsSQL = `SELECT e.event_id, e.author_id, e.payload, e.rowid FROM sync_events e
	WHERE e.event_id = ?1
	   OR e.event_id IN (SELECT event_id FROM decision_events WHERE decision_id = ?1)
	   OR e.event_id IN (SELECT de.event_id FROM decision_events de JOIN sync_events x ON x.event_id = de.event_id
	        WHERE de.kind = 'request' AND json_valid(x.payload)
	          AND EXISTS (SELECT 1 FROM json_each(x.payload, '$.decision.supersedes') j WHERE j.value = ?1))
	ORDER BY (e.event_id = ?1) DESC, e.rowid`

// LoadDecisionJournal reads one card, including the current ticket path,
// from a single WAL snapshot. Other cards may see later commits.
func (s *Store) LoadDecisionJournal(ctx context.Context, id string) (j DecisionJournal, err error) {
	// Sampled before the snapshot: a write that adds the owed proof table and
	// commits meanwhile must not make this older snapshot report a loss.
	proofsMayBeAbsent := s.writeRefused || s.decisions.proofsOwed.Load()
	tx, err := s.readDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return j, fmt.Errorf("begin decision snapshot: %w", err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, fmt.Errorf("rollback decision snapshot: %w", rollbackErr))
		}
	}()
	j = DecisionJournal{ID: id, Rebuilding: s.decisions.pending.Load() || s.decisions.rebuilding.Load(), LocalWrites: map[string]string{}, LocalProofs: map[string]DecisionProofFact{}, FirstSeen: map[string]time.Time{}}
	if err := readDecisionEvents(ctx, tx, &j); err != nil {
		return j, err
	}
	if len(j.Events) == 0 || j.Events[0].EventID != id {
		return j, fmt.Errorf("decision %q: %w", id, model.ErrNotFound)
	}
	if err := readDecisionDeletes(ctx, tx, &j); err != nil {
		return j, err
	}
	// The local facts come before the scope, which joins the same first-seen
	// table: a damaged local table is then reported by its own name.
	if err := readDecisionLocal(ctx, tx, proofsMayBeAbsent, &j); err != nil {
		return j, err
	}
	if err := readDecisionScope(ctx, tx, &j); err != nil {
		return j, err
	}
	if err := readDecisionTicket(ctx, tx, &j); err != nil {
		return j, err
	}
	if err := tx.Commit(); err != nil {
		return j, fmt.Errorf("commit decision snapshot: %w", err)
	}
	return j, nil
}

func readDecisionEvents(ctx context.Context, tx *sql.Tx, j *DecisionJournal) error {
	rows, err := tx.QueryContext(ctx, decisionEventsSQL, j.ID)
	if err != nil {
		if installed, checkErr := tableExists(ctx, tx, "decision_index_meta"); checkErr == nil && !installed {
			err = model.ErrNotFound
		}
		return fmt.Errorf("read decision events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var e DecisionJournalEvent
		var payload string
		if err := rows.Scan(&e.EventID, &e.Author, &payload, &e.Row); err != nil {
			return fmt.Errorf("scan decision event: %w", err)
		}
		to, decision, ok := decisionMembers(payload)
		if !ok {
			continue // not a decision comment; the fold never sees it
		}
		if e.EventID == j.ID {
			j.RequestBody = payload
		}
		e.To, e.Decision = to, decision
		j.Events = append(j.Events, e)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read decision events: %w", err)
	}
	return nil
}

// decisionChainIDs is the condition on decision_ticket_refs.decision_id for the
// request (?1) and every request of its scope whose supersedes names it, so a
// superseder invalidated by a deleted ticket reaches the fold (ADR-008 section
// 3.4 rules 1 and 4). Rule 4 ignores a supersedes from another scope, so the
// deletes of such a request say nothing about this one; starting from the scope
// also keeps the query from parsing every request in the journal (pinned by
// TestDecisionScopeQueries_UseIndexes).
const decisionChainIDs = `(decision_id = ?1 OR decision_id IN
	(SELECT x.event_id FROM sync_events x
	  WHERE x.event_id IN ` + decisionScopeIDs + ` AND json_valid(x.payload)
	    AND EXISTS (SELECT 1 FROM json_each(x.payload, '$.decision.supersedes') j WHERE j.value = ?1)))`

// readDecisionDeletes loads the journal deletes that can affect the request's
// ticket chain (matched through decision_ticket_refs, by uid or by path), of
// the request and of every request of its scope whose supersedes names it. The path is the
// payload path when present and the envelope node id otherwise, as
// heldTicketDeletes reads it (ADR-008 section 3.5), so a delete whose node id a
// rename rewrote still matches.
func readDecisionDeletes(ctx context.Context, tx *sql.Tx, j *DecisionJournal) error {
	deletes, ids, err := queryDecisionDeletes(ctx, tx, decisionChainDeletesSQL, j.ID)
	if err != nil {
		return err
	}
	j.Deletes = deletes
	for _, id := range ids {
		if t, ok, err := decisionSeen(ctx, tx, id); err != nil {
			return err
		} else if ok && (j.DeleteSeen == nil || t.Before(*j.DeleteSeen)) {
			j.DeleteSeen = &t
		}
	}
	return nil
}

func decisionSeen(ctx context.Context, tx *sql.Tx, id string) (time.Time, bool, error) {
	var at string
	err := tx.QueryRowContext(ctx, `SELECT seen_at FROM decision_first_seen WHERE event_id = ?`, id).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read first seen: %w", err)
	}
	t, err := parseDecisionTime(at)
	return t, err == nil, err
}

// readDecisionLocal loads the local facts: who wrote what here, first-seen
// times, the baseline, and the acknowledgements.
func readDecisionLocal(ctx context.Context, tx *sql.Tx, readOnly bool, j *DecisionJournal) error {
	if err := readDecisionProofs(ctx, tx, readOnly, j); err != nil {
		return err
	}
	for _, e := range j.Events {
		var as string
		err := tx.QueryRowContext(ctx, `SELECT written_as FROM decision_local_writes WHERE event_id = ?`, e.EventID).Scan(&as)
		if err == nil {
			j.LocalWrites[e.EventID] = as
		} else if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read local write: %w", err)
		}
		t, ok, err := decisionSeen(ctx, tx, e.EventID)
		if err != nil {
			return err
		}
		if ok {
			j.FirstSeen[e.EventID] = t
		}
	}
	var base sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT baseline_at FROM decision_local_meta WHERE id = 1`).Scan(&base); err != nil {
		return fmt.Errorf("read decision baseline: %w", err)
	}
	if base.Valid {
		t, err := parseDecisionTime(base.String)
		if err != nil {
			return err
		}
		j.BaselineAt = &t
	}
	return readDecisionAcks(ctx, tx, j)
}

func readDecisionAcks(ctx context.Context, tx *sql.Tx, j *DecisionJournal) error {
	rows, err := tx.QueryContext(ctx, `SELECT by_author, kind, acked_at FROM decision_acks WHERE decision_id = ?`, j.ID)
	if err != nil {
		return fmt.Errorf("read decision acks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var a DecisionAckRow
		var at string
		if err = rows.Scan(&a.By, &a.Kind, &at); err != nil {
			return fmt.Errorf("scan decision ack: %w", err)
		}
		if a.At, err = parseDecisionTime(at); err != nil {
			return err
		}
		j.Acks = append(j.Acks, a)
	}
	if err = rows.Err(); err != nil {
		return fmt.Errorf("read decision acks: %w", err)
	}
	return nil
}

// A missing live node is a presentation fact. A missing request mapping
// or an unreadable display path is not a valid card.
func readDecisionTicket(ctx context.Context, tx *sql.Tx, j *DecisionJournal) error {
	err := tx.QueryRowContext(ctx, `SELECT e.node_id, n.id IS NULL
		FROM decision_index i JOIN sync_events e ON e.event_id = i.decision_id
		LEFT JOIN nodes n ON n.id = e.node_id AND n.deleted_at IS NULL
		WHERE i.decision_id = ?`, j.ID).Scan(&j.NodeID, &j.TicketMissing)
	if err != nil {
		return fmt.Errorf("read decision ticket: %w", err)
	}
	if j.NodeID == "" {
		return errors.New("read decision ticket: empty display path")
	}
	return nil
}

// FindDecisionEventsByKey returns every stored event by (author, request_key).
func (s *Store) FindDecisionEventsByKey(ctx context.Context, author, key string) ([]DecisionKeyRow, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT event_id, COALESCE(kind,''), COALESCE(payload_sha256,''), COALESCE(decision_id,'')
		FROM decision_events WHERE author = ? AND request_key = ? ORDER BY journal_rowid`, author, key)
	if err != nil {
		return nil, s.decisionSetReadErr(ctx, "find decision by key", err)
	}
	defer func() { _ = rows.Close() }()
	var out []DecisionKeyRow
	for rows.Next() {
		var r DecisionKeyRow
		if err := rows.Scan(&r.EventID, &r.Kind, &r.PayloadSHA256, &r.DecisionID); err != nil {
			return nil, fmt.Errorf("scan decision key: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) queryIDs(ctx context.Context, what, query string, args ...any) ([]string, error) {
	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, s.decisionSetReadErr(ctx, what, err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan %s: %w", what, err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// DecisionIDsByKey lists the requests of (asker, key).
func (s *Store) DecisionIDsByKey(ctx context.Context, asker, key string) ([]string, error) {
	return s.queryIDs(ctx, "decisions by key", `SELECT decision_id FROM decision_index WHERE asker = ? AND key = ?`, asker, key)
}

// ListDecisionRequestIDs lists request ids; an empty filter value matches all.
func (s *Store) ListDecisionRequestIDs(ctx context.Context, addressee, asker, category string) ([]string, error) {
	return s.queryIDs(ctx, "list decisions", `SELECT decision_id FROM decision_index
		WHERE (?1 = '' OR addressee = ?1) AND (?2 = '' OR asker = ?2) AND (?3 = '' OR category = ?3)`, addressee, asker, category)
}

// CountDecisionRequestsSince counts the asker's requests raised at or after
// since. A request with an unknown raised_at never counts.
func (s *Store) CountDecisionRequestsSince(ctx context.Context, asker string, since time.Time) (int, error) {
	var n int
	err := s.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM decision_index WHERE asker = ? AND raised_at IS NOT NULL AND raised_at >= ?`,
		asker, decisionTime(since)).Scan(&n)
	if err != nil {
		return 0, s.decisionSetReadErr(ctx, "count raised decisions", err)
	}
	return n, nil
}
