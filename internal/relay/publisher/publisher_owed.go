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

	// owedEmpty is set only when the pass saw relay_owed empty after it
	// decided the batch, so the release plan need not read it again.
	owedEmpty bool
}

// recordHeld makes the batch's decision durable before the append (FR-21
// §6.2): one transaction raises the published mark and records the held rows.
// A batch that holds nothing, over a relay_owed that is empty, has nothing to
// record and nothing stale to clear (the mark was raised to the batch bound by
// MarkRelayFraming), so it opens no transaction and reports owedEmpty.
func (p *Publisher) recordHeld(ctx context.Context, through int64, held []sqlite.RelayOwedRow) (owedEmpty bool, err error) {
	if len(held) == 0 {
		owed, owedErr := p.cfg.Journal.HasRelayOwed(ctx)
		if owedErr != nil {
			return false, owedErr
		}
		if !owed {
			return true, nil
		}
	}
	return false, p.cfg.Journal.MarkRelayFramingHeld(ctx, through, held)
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
	subjects, err := p.orderSubjects(ctx, rows, ids, cursor)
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

// orderSubjects reads what the order decision needs of the batch's rows, except
// for the creations of tasks on the board under no parent: such an event has
// one line, the task itself, whose creation is the event, so it is never owed
// and its lines are not read (an id missing from the result is framed, as an
// id with no sync_events row is). The common batch is made of such creations,
// and reading the lines of each costs several times what framing it does.
// after is the cursor the batch was read from; the rows are in journal order.
func (p *Publisher) orderSubjects(ctx context.Context, rows []sqlite.RelayJournalEvent, ids []string, after int64,
) (map[string]sqlite.RelayOrderEvent, error) {
	if !anyCreation(rows) {
		return p.cfg.Journal.RelayOrderSubjects(ctx, ids)
	}
	// One read of the journal range the batch covers, no list of ids.
	roots, err := p.cfg.Journal.RelayRootTasks(ctx, after, rows[len(rows)-1].Seq)
	if err != nil {
		return nil, fmt.Errorf("read the root tasks of the batch: %w", err)
	}
	rest := make([]string, 0, len(ids))
	for i, r := range rows {
		if !isCreation(r) || !roots[r.Event.UID] {
			rest = append(rest, ids[i])
		}
	}
	return p.cfg.Journal.RelayOrderSubjects(ctx, rest)
}

// isCreation reports a creation event that names its task by uid.
func isCreation(r sqlite.RelayJournalEvent) bool {
	return r.Event.OpType == model.OpCreateNode && r.Event.UID != ""
}

// anyCreation reports whether one of rows is a creation (isCreation).
func anyCreation(rows []sqlite.RelayJournalEvent) bool {
	for _, r := range rows {
		if isCreation(r) {
			return true
		}
	}
	return false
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
