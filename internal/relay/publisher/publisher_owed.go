// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher

import (
	"context"
	"fmt"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// The relay publish order (MTIX-112.17.16.37.2; founder rulings DESK-1.375 and
// DESK-1.513; design r3, audit r3). A relay peer never receives a task whose
// creation was not framed before its events, so it would quarantine or stall
// on each of them. The publisher therefore frames a journal row only when, on
// every line of the row (its own task, a link's target, and the tasks above
// each), the creation of the task is framed before it. Any other row is
// recorded as owed before the batch is appended, and released after its
// creations are framed (publisher_release.go). Per-task order is kept; a
// released event can reach readers after events journaled later.

// orderBatch is one batch of the journal: the rows to frame now and the
// journal sequence of the last row read, held rows included, which the cursor
// advances to (audit r3 N3).
type orderBatch struct {
	rows []sqlite.RelayJournalEvent
	last int64
}

// passWriter is the writer of one pass and what its segment holds.
type passWriter struct {
	w       *segment.Writer
	epoch   uint16
	cursor  int64 // the journal position the store holds, as far as this pass moved it
	content segContent
}

// anyFramed reports whether one of the creations is framed.
func anyFramed(cs []sqlite.RelayOrderCreation, framed func(sqlite.RelayOrderCreation) bool) bool {
	for _, c := range cs {
		if framed(c) {
			return true
		}
	}
	return false
}

// lacking returns the topmost task on the lines of ev that has no framed
// creation, and whether the event's own task is one of them.
func lacking(ev sqlite.RelayOrderEvent, framed func(sqlite.RelayOrderCreation) bool) (*sqlite.RelayOrderLine, bool) {
	var top *sqlite.RelayOrderLine
	own := false
	for i := range ev.Lines {
		l := &ev.Lines[i]
		if anyFramed(l.Creations, framed) {
			continue
		}
		if top == nil || l.Depth > top.Depth {
			top = l
		}
		own = own || (l.Own && l.Depth == 0)
	}
	return top, own
}

// decideBatch splits rows, in journal order, into the rows that may be framed
// now and the rows that are owed. A creation counts as framed for a row when
// it is the row itself, or is journaled before it and is framed: at or below
// the cursor and not owed, or in this batch and not held. A delete of a task
// whose own creation is not framed is retired, never sent: it was made before
// the creation was logged, and a teammate's copy of the task stays live. An
// event of a task that is gone from the board is retired unless its creation
// is framed (a replay of history that was already published).
func (p *Publisher) decideBatch(ctx context.Context, rows []sqlite.RelayJournalEvent, cursor int64,
) ([]sqlite.RelayJournalEvent, []sqlite.RelayOwedRow, error) {
	ids := make([]string, len(rows))
	inBatch := make(map[string]bool, len(rows))
	for i, r := range rows {
		ids[i] = r.Event.EventID
		inBatch[r.Event.EventID] = true
	}
	subjects, err := p.cfg.Journal.RelayOrderSubjects(ctx, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("decide the relay publish order: %w", err)
	}
	owedHere := make(map[string]bool)
	var publish []sqlite.RelayJournalEvent
	var held []sqlite.RelayOwedRow
	for _, r := range rows {
		ev, ok := subjects[r.Event.EventID]
		if !ok {
			publish = append(publish, r)
			continue
		}
		id, seq := r.Event.EventID, r.Seq
		framed := func(c sqlite.RelayOrderCreation) bool {
			if c.EventID == id {
				return true
			}
			if c.Seq >= seq || owedHere[c.EventID] {
				return false
			}
			// A creation past the cursor is the batch's to frame; one at or
			// below it was framed by an earlier pass unless it is owed.
			return (c.Seq <= cursor && c.Owed == "") || (c.Seq > cursor && inBatch[c.EventID])
		}
		row, isOwed := orderVerdict(r, ev, framed)
		if !isOwed {
			publish = append(publish, r)
			continue
		}
		owedHere[id] = true
		held = append(held, row)
	}
	return publish, held, nil
}

// orderVerdict says whether row is owed under the framed test and, if so,
// the owed row to record.
func orderVerdict(r sqlite.RelayJournalEvent, ev sqlite.RelayOrderEvent,
	framed func(sqlite.RelayOrderCreation) bool,
) (sqlite.RelayOwedRow, bool) {
	row := sqlite.RelayOwedRow{EventID: r.Event.EventID, Seq: r.Seq, State: sqlite.RelayOwedHeld}
	if ev.Gone {
		if anyFramed(ev.GoneCreation, framed) {
			return row, false
		}
		row.SubjectUID, row.SubjectNode, row.State = ev.UID, ev.NodeID, sqlite.RelayOwedRetired
		return row, true
	}
	top, own := lacking(ev, framed)
	if top == nil {
		return row, false
	}
	row.SubjectUID, row.SubjectNode = top.UID, top.TaskID
	if r.Event.OpType == model.OpDelete && own {
		row.State = sqlite.RelayOwedRetired
	}
	return row, true
}
