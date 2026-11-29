// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hyper-swe/mtix/internal/format"
)

// The history half of DryRunStaged (MTIX-2.3.2.3.1, FR-7.8): it counts the
// history entries the in-memory union (insertExportHistory, historyUnion.add)
// would store, in memory bounded by one entry. The union's skip rules are the
// union's own predicates (beyondSkew, isLegacyHistoryKey,
// malformedRetentionMarker, entryTrimmed, clampCutoff, sameHistoryEntry,
// sameEventContent); only the bookkeeping that the in-memory union keeps in
// maps (one copy of each id, the event-key groups) lives in the stage_hist table.

// historyEventKey is the stage_hist event key of e: the hex of the task uid, the
// event id and the field, which the store holds once (idx_task_history_event).
func historyEventKey(e exportHistoryEntry) string {
	return fmt.Sprintf("%x:%x:%x", e.TaskUID, format.EventID(e.EventID), e.Field)
}

// countHistoryEntries counts the history entries of the staged file (on its
// nodes and top-level) that the import would store, under the rules of
// historyUnion.uniqueEntries and historyUnion.add: an id the file repeats with
// other content, and the entries of an event key the file shares across ids with
// differing content, are dropped; of identical copies the smallest id stands;
// then an entry dated past the clock-skew limit, keyed by a legacy dot id,
// a malformed retention marker, an id the store holds, a change entry the
// store trimmed (its retention cutoff, read by key) and an event key the store
// holds under another id are skipped. Both modes union history the same way.
func (s *Store) countHistoryEntries(ctx context.Context, tx *sql.Tx, st *StagedExport) (int64, error) {
	st.histMu.Lock()
	defer st.histMu.Unlock()
	if err := st.recordHistory(ctx); err != nil {
		return 0, err
	}
	u := newHistoryUnion(s.clock())
	var added int64
	for after := 0; ; {
		page, err := st.readHistPage(ctx, after)
		if err != nil {
			return 0, err
		}
		for _, p := range page {
			e, decodeErr := decodeStaged[exportHistoryEntry](p.body, "history entry")
			if decodeErr != nil {
				return 0, decodeErr
			}
			stored, storeErr := st.entryIsStored(ctx, tx, &u, e)
			if storeErr != nil {
				return 0, storeErr
			}
			if stored {
				added++
			}
			after = p.ord
		}
		if len(page) < stagePageRows {
			return added, nil
		}
	}
}

// recordHistory copies the distinct history entries of the file into stage_hist.
func (st *StagedExport) recordHistory(ctx context.Context) error {
	if _, err := st.db.ExecContext(ctx, stagedHistClearSQL); err != nil {
		return fmt.Errorf("clear the staged history scratch: %w", err)
	}
	err := st.eachStagedNode(ctx, st.db, func(_ int, n *exportNode) error {
		for _, e := range n.History {
			if err := st.recordEntry(ctx, e); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return st.eachStagedRow(ctx, stageHistory, func(body []byte) error {
		e, decodeErr := decodeStaged[exportHistoryEntry](body, "history entry")
		if decodeErr != nil {
			return decodeErr
		}
		return st.recordEntry(ctx, e)
	})
}

// recordEntry records e in stage_hist by its id. An identical copy of an entry
// is recorded once; an id the file repeats with other content is marked bad (the
// union drops every copy of it).
func (st *StagedExport) recordEntry(ctx context.Context, e exportHistoryEntry) error {
	body, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode history entry %s: %w", e.ID, err)
	}
	var evk any // NULL: an entry without an event id is in no event-key group
	if e.EventID != "" {
		evk = historyEventKey(e)
	}
	res, err := st.db.ExecContext(ctx, stagedHistAddSQL, e.ID, evk, body)
	if err != nil {
		return fmt.Errorf("record history entry %s: %w", e.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("record history entry %s: %w", e.ID, err)
	}
	if n == 1 {
		return nil
	}
	var first []byte
	if readErr := st.db.QueryRowContext(ctx, stagedHistFirstSQL, e.ID).Scan(&first); readErr != nil {
		return fmt.Errorf("read the first copy of history entry %s: %w", e.ID, readErr)
	}
	prior, err := decodeStaged[exportHistoryEntry](first, "history entry")
	if err != nil || sameHistoryEntry(prior, e) {
		return err
	}
	if _, markErr := st.db.ExecContext(ctx, stagedHistBadSQL, e.ID); markErr != nil {
		return fmt.Errorf("mark history entry %s: %w", e.ID, markErr)
	}
	return nil
}

// readHistPage reads up to stagePageRows recorded entries after place after.
func (st *StagedExport) readHistPage(ctx context.Context, after int) (page []stagedBody, err error) {
	rows, queryErr := st.db.QueryContext(ctx, stagedHistPageSQL, after, stagePageRows)
	if queryErr != nil {
		return nil, fmt.Errorf("read staged history: %w", queryErr)
	}
	defer func() { err = afterClose(rows.Close(), "staged history", err) }()
	for rows.Next() {
		var b stagedBody
		if scanErr := rows.Scan(&b.ord, &b.body); scanErr != nil {
			return nil, fmt.Errorf("scan staged history: %w", scanErr)
		}
		page = append(page, b)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("read staged history: %w", rowsErr)
	}
	return page, nil
}

// entryIsStored reports whether the union would insert e, which the file holds
// once (an id repeated with other content is not in the page), deciding in the
// order of historyUnion.add and writing nothing.
func (st *StagedExport) entryIsStored(ctx context.Context, tx *sql.Tx, u *historyUnion, e exportHistoryEntry) (bool, error) {
	if u.beyondSkew(e) || isLegacyHistoryKey(e.TaskUID) || malformedRetentionMarker(e) {
		return false, nil
	}
	away, err := st.collapsedAway(ctx, e)
	if err != nil || away {
		return false, err
	}
	missing, err := absent(ctx, tx, liveHistoryEntrySQL, e.ID)
	if err != nil || !missing {
		return false, err // the store holds the id: present, or a conflict the local row wins
	}
	trimmed, err := trimmedInStore(ctx, tx, u.now, e)
	if err != nil || trimmed {
		return false, err
	}
	if e.EventID == "" {
		return true, nil
	}
	// The unique event key keeps one entry per event: another id holding it wins.
	return absent(ctx, tx, liveHistoryEventSQL, e.TaskUID, e.EventID, e.Field)
}

// trimmedInStore reports whether e is a change entry this store trimmed: at or
// before the retention cutoff of its task (historyUnion.trimmedByRetention).
func trimmedInStore(ctx context.Context, tx *sql.Tx, now string, e exportHistoryEntry) (bool, error) {
	var cutoff string
	err := tx.QueryRowContext(ctx, liveHistoryCutoffSQL, e.TaskUID).Scan(&cutoff)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the retention cutoff of %s: %w", e.TaskUID, err)
	}
	return entryTrimmed(clampCutoff(cutoff, now), true, e), nil
}

// collapsedAway reports whether the union drops e because the file holds its
// event key under other ids (historyUnion.collapseEventKeys): of identical
// copies the smallest id stands, and when the copies differ none does.
func (st *StagedExport) collapsedAway(ctx context.Context, e exportHistoryEntry) (bool, error) {
	if e.EventID == "" {
		return false, nil
	}
	evk := historyEventKey(e)
	var n int
	var smallest sql.NullString
	if err := st.db.QueryRowContext(ctx, stagedHistGroupSQL, evk).Scan(&n, &smallest); err != nil {
		return false, fmt.Errorf("count the entries of history event %s: %w", format.EventID(e.EventID), err)
	}
	if n < 2 {
		return false, nil
	}
	if e.ID != smallest.String {
		return true, nil
	}
	return st.groupDiffers(ctx, evk, e)
}

// groupDiffers reports whether an entry of e's event key states another event
// than e (historyUnion.collapseGroup).
func (st *StagedExport) groupDiffers(ctx context.Context, evk string, e exportHistoryEntry) (differs bool, err error) {
	rows, queryErr := st.db.QueryContext(ctx, stagedHistGroupRestSQL, evk, e.ID)
	if queryErr != nil {
		return false, fmt.Errorf("read the entries of history event %s: %w", format.EventID(e.EventID), queryErr)
	}
	defer func() { err = afterClose(rows.Close(), "staged history event", err) }()
	for rows.Next() {
		var body []byte
		if scanErr := rows.Scan(&body); scanErr != nil {
			return false, fmt.Errorf("scan a staged history entry: %w", scanErr)
		}
		other, decodeErr := decodeStaged[exportHistoryEntry](body, "history entry")
		if decodeErr != nil {
			return false, decodeErr
		}
		if !sameEventContent(e, other) {
			return true, nil
		}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return false, fmt.Errorf("read the entries of history event %s: %w", format.EventID(e.EventID), rowsErr)
	}
	return false, nil
}
