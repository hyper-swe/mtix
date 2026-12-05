// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
)

// Relay events owed to the medium (MTIX-112.17.16.37.2, design r3, audit r3).
// The publisher frames a journal row only when the creation of every task on
// its lines is framed before it; a row that is not publishable yet is recorded
// here, before the batch is appended, and released once its creations are
// framed. Local meta, never synced; DiscardLocal clears it with the journal it
// indexes into.

// Relay owed states.
const (
	// RelayOwedHeld is a row waiting for the creations it depends on.
	RelayOwedHeld = "held"

	// RelayOwedReleasing is a row in a release run that is recorded but not
	// committed: it may be on the medium, in part or whole.
	RelayOwedReleasing = "releasing"

	// RelayOwedRetired is a row that is never sent: a delete made before the
	// task's creation was logged, or an event of a task gone from the board.
	RelayOwedRetired = "retired"
)

// RelayOwedRow is one journal row the relay publisher owes the medium. State
// is one of the RelayOwed constants; an empty State on a row passed to
// MarkRelayFramingHeld means held. Foreign is set by ReadRelayOwed when the
// event was authored on another machine than this store's.
type RelayOwedRow struct {
	EventID     string
	Seq         int64
	SubjectUID  string
	SubjectNode string
	State       string
	Foreign     bool
}

// MarkRelayFramingHeld records that the rows through upTo are about to be
// framed and that held of them are not (FR-21 §6.2): one transaction raises the
// published mark and records the held rows, so the decision is durable before
// the first append. A row already owed keeps its state, except that a held row
// the batch now retires is retired. A held row past the cursor that this
// decision no longer holds (its creation is in order now) leaves the table:
// the batch frames it in order (audit r3 N2).
func (s *Store) MarkRelayFramingHeld(ctx context.Context, upTo int64, held []RelayOwedRow) error {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("mark relay framing: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if herr := raiseRelayPublishedHWM(ctx, tx, upTo); herr != nil {
		return herr
	}
	ids := make([]string, len(held))
	for i, r := range held {
		ids[i] = r.EventID
		if rerr := recordRelayHeld(ctx, tx, r); rerr != nil {
			return rerr
		}
	}
	list, err := hexIDList(ids)
	if err != nil {
		return fmt.Errorf("mark relay framing: %w", err)
	}
	// Held rows between the cursor and the bound that this decision does not
	// hold are publishable now; they are framed with the batch, not released.
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM relay_owed WHERE state = 'held' AND seq > COALESCE((SELECT cursor FROM relay_push_cursor WHERE id = 1), 0)
		  AND seq <= ? AND event_id NOT IN (SELECT CAST(unhex(value) AS TEXT) FROM json_each(?))`,
		upTo, list); err != nil {
		return fmt.Errorf("mark relay framing: clear rows now publishable: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("mark relay framing: %w", err)
	}
	return nil
}

// recordRelayHeld writes one owed row of a batch decision.
func recordRelayHeld(ctx context.Context, tx *sql.Tx, r RelayOwedRow) error {
	state := RelayOwedHeld
	if r.State == RelayOwedRetired {
		state = RelayOwedRetired
	}
	// Record the row; one already recorded keeps its state, so a replay never
	// turns a releasing or retired row back into held; held becomes retired.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO relay_owed (event_id, seq, subject_uid, subject_node, state) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(event_id) DO UPDATE SET state = excluded.state
		WHERE relay_owed.state = 'held' AND excluded.state = 'retired'`,
		r.EventID, r.Seq, r.SubjectUID, r.SubjectNode, state); err != nil {
		return fmt.Errorf("record held relay event %s: %w", format.EventID(r.EventID), err)
	}
	return nil
}

// HasRelayOwed reports whether relay_owed holds any row (FR-21 §6.2): a pass
// over an empty table has nothing to record, clear or release.
func (s *Store) HasRelayOwed(ctx context.Context) (bool, error) {
	var has bool
	// One probe of the table's rowid b-tree; the table is local meta and small.
	if err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM relay_owed)`).Scan(&has); err != nil {
		return false, fmt.Errorf("check relay owed: %w", err)
	}
	return has, nil
}

// ReadRelayOwed returns every owed row in journal order, with whether its
// event was authored on another machine.
func (s *Store) ReadRelayOwed(ctx context.Context) ([]RelayOwedRow, error) {
	// Owed rows are few; the table is read whole in journal order, each row
	// joined to its event by primary key for the author's machine.
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT o.event_id, o.seq, o.subject_uid, o.subject_node, o.state,
		       COALESCE(e.author_machine_hash, '') <> ''
		       AND COALESCE((SELECT value FROM meta WHERE key = 'meta.sync.machine_hash'), '') <> ''
		       AND e.author_machine_hash <> (SELECT value FROM meta WHERE key = 'meta.sync.machine_hash')
		FROM relay_owed o LEFT JOIN sync_events e ON e.event_id = o.event_id
		ORDER BY o.seq, o.event_id`)
	if err != nil {
		return nil, fmt.Errorf("read relay owed: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []RelayOwedRow
	for rows.Next() {
		var r RelayOwedRow
		if err := rows.Scan(&r.EventID, &r.Seq, &r.SubjectUID, &r.SubjectNode, &r.State, &r.Foreign); err != nil {
			return nil, fmt.Errorf("scan relay owed: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read relay owed: %w", err)
	}
	return out, nil
}

// HasRelayOwedSubject reports whether a held row names a task whose uid is in
// uids: the gate of the on-commit release (FR-21 §6.2; the tick is the
// guarantee).
func (s *Store) HasRelayOwedSubject(ctx context.Context, uids []string) (bool, error) {
	if len(uids) == 0 {
		return false, nil
	}
	list, err := hexIDList(uids)
	if err != nil {
		return false, fmt.Errorf("check relay owed subjects: %w", err)
	}
	var has bool
	// Held rows of the named tasks, by idx_relay_owed_subject. The uids are
	// bound hex encoded so a uid that is not valid UTF-8 survives json_each.
	err = s.readDB.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM relay_owed WHERE state = 'held'
		               AND subject_uid IN (SELECT CAST(unhex(value) AS TEXT) FROM json_each(?)))`, list).Scan(&has)
	if err != nil {
		return false, fmt.Errorf("check relay owed subjects: %w", err)
	}
	return has, nil
}

// setRelayOwedState moves the named rows from one state to another in one
// transaction.
func (s *Store) setRelayOwedState(ctx context.Context, ids []string, from, to string) error {
	if len(ids) == 0 {
		return nil
	}
	list, err := hexIDList(ids)
	if err != nil {
		return fmt.Errorf("mark relay owed %s: %w", to, err)
	}
	// Move the named rows between states; a row in any other state is left alone.
	if _, err := s.writeDB.ExecContext(ctx, `
		UPDATE relay_owed SET state = ? WHERE state = ?
		  AND event_id IN (SELECT CAST(unhex(value) AS TEXT) FROM json_each(?))`, to, from, list); err != nil {
		return fmt.Errorf("mark relay owed %s: %w", to, err)
	}
	return nil
}

// MarkRelayReleasing records, before it is appended, the release run ids
// (FR-21 §6.2a item 3: the recorded release run).
func (s *Store) MarkRelayReleasing(ctx context.Context, ids []string) error {
	return s.setRelayOwedState(ctx, ids, RelayOwedHeld, RelayOwedReleasing)
}

// RetireRelayOwed retires held rows: nothing of them is left to send.
func (s *Store) RetireRelayOwed(ctx context.Context, ids []string) error {
	return s.setRelayOwedState(ctx, ids, RelayOwedHeld, RelayOwedRetired)
}

// CommitRelayRelease ends a release run that is on the medium: in one
// transaction next_rs becomes the larger of itself and nextRS for the given
// publisher epoch and the rows leave relay_owed. The journal cursor does not
// move. When the epoch changed between the append and this commit
// (ResetRelayPublisher) it changes nothing and returns an error wrapping
// model.ErrConflict: the rows stay releasing and the next pass re-sends the
// run under the new epoch (FR-21 §6.2a item 4).
func (s *Store) CommitRelayRelease(ctx context.Context, ids []string, epoch uint16, nextRS uint64) error {
	list, err := hexIDList(ids)
	if err != nil {
		return fmt.Errorf("commit relay release: %w", err)
	}
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("commit relay release: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// #nosec G115 -- nextRS is a relay sequence bounded by the journal.
	res, err := tx.ExecContext(ctx,
		`UPDATE relay_push_cursor SET next_rs = MAX(next_rs, ?) WHERE id = 1 AND pub_epoch = ?`,
		int64(nextRS), int64(epoch))
	if err != nil {
		return fmt.Errorf("commit relay release: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return fmt.Errorf("commit relay release: the publisher epoch is no longer %d: %w", epoch, model.ErrConflict)
	}
	// The released rows leave the table with the next_rs that covers them.
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM relay_owed WHERE state = 'releasing'
		  AND event_id IN (SELECT CAST(unhex(value) AS TEXT) FROM json_each(?))`, list); err != nil {
		return fmt.Errorf("commit relay release: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit relay release: %w", err)
	}
	return nil
}

// rewindRelayOwedForEpoch turns every releasing row back to held, inside the
// transaction that changes the publisher epoch: the recorded run is not
// re-sent as it stands. A releasing edit at or below the floor can wait for a
// creation above it, and the replay frames that creation again; the release
// gate re-evaluates each row against the rewound cursor and sends it after
// its creation (audit r3 N2, FR-21 §6.2a item 4).
func rewindRelayOwedForEpoch(ctx context.Context, db relayExecer) error {
	// Every releasing row goes back through the ordinary release gate; no
	// floor bounds it because the gate reads the rewound cursor.
	if _, err := db.ExecContext(ctx,
		`UPDATE relay_owed SET state = 'held' WHERE state = 'releasing'`); err != nil {
		return fmt.Errorf("rewind relay owed: %w", err)
	}
	return nil
}

// rewindRelayOwed turns the releasing rows above a rewound cursor back to
// held, inside the rewinding transaction of a republish, which keeps the
// epoch: the replay frames the rows below them again and they are released
// after their creations once more (audit r3 N2).
func rewindRelayOwed(ctx context.Context, db relayExecer, floorSeq int64) error {
	// Rows above the floor go back through the ordinary release gate.
	if _, err := db.ExecContext(ctx,
		`UPDATE relay_owed SET state = 'held' WHERE state = 'releasing' AND seq > ?`, floorSeq); err != nil {
		return fmt.Errorf("rewind relay owed: %w", err)
	}
	return nil
}
