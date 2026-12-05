// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// The release of owed relay rows (MTIX-112.17.16.37.2, design r3 sections 1
// and 2, audit r3 N1 and N2). A held row is released once the creation of
// every task on its lines is framed, in ascending journal order, into a
// fresh segment, in chunks of at most segment.AheadBound(BatchLimit) rows.
// Each chunk is recorded as releasing before it is appended and committed
// (next_rs stored under the epoch guard, rows removed) before more is
// appended, so a kill leaves the medium ahead of the store by at most one
// chunk, which a restart adopts by content (ahead.go).

// segContent is what the segment a writer is positioned in holds, as far as
// the release rules care: a release run starts a fresh segment and no
// ordinary row is appended after one in the same segment, so a release run
// is never mixed with records of other journal positions (FR-21 §6.2).
type segContent int

const (
	segOther   segContent = iota // ordinary records, or not known
	segFresh                     // no record yet
	segRelease                   // a release run
)

// releasePlan is what a pass owes the medium besides its ordinary batch: the
// run recorded as releasing by an earlier pass and not committed, and the
// rows that are releasable now.
type releasePlan struct {
	recorded []sqlite.RelayJournalEvent
	next     []sqlite.RelayJournalEvent
}

func (r releasePlan) empty() bool { return len(r.recorded) == 0 && len(r.next) == 0 }

// planRelease reads the owed rows and, when the gate fires, evaluates which
// held rows are releasable (design r3 section 1): every tick evaluates them,
// the first pass of a run evaluates them, and an on-commit pass evaluates
// them only when its batch holds an event of a task an owed row names.
func (p *Publisher) planRelease(ctx context.Context, pos sqlite.RelayPushPosition, b orderBatch, gated bool,
) (releasePlan, error) {
	var plan releasePlan
	if b.owedEmpty {
		return plan, nil // the batch decision found relay_owed empty
	}
	owed, err := p.cfg.Journal.ReadRelayOwed(ctx)
	if err != nil || len(owed) == 0 {
		return plan, err
	}
	var recorded []string
	for _, r := range owed {
		if r.State == sqlite.RelayOwedReleasing {
			recorded = append(recorded, r.EventID)
		}
	}
	if plan.recorded, err = p.cfg.Journal.ReadRelayJournalEvents(ctx, recorded); err != nil {
		return plan, err
	}
	fire, err := p.releaseGate(ctx, b, gated)
	if err != nil || !fire {
		return plan, err
	}
	p.evaluated = true
	plan.next, err = p.releasable(ctx, pos, owed, plan.recorded)
	return plan, err
}

// releaseGate says whether this pass evaluates the owed rows.
func (p *Publisher) releaseGate(ctx context.Context, b orderBatch, gated bool) (bool, error) {
	if !gated || !p.evaluated {
		return true, nil
	}
	uids := make([]string, 0, len(b.rows))
	for _, r := range b.rows {
		if r.Event.UID != "" {
			uids = append(uids, r.Event.UID)
		}
	}
	return p.cfg.Journal.HasRelayOwedSubject(ctx, uids)
}

// releasable walks the held rows the cursor has reached, in ascending journal
// order, and returns the events that may be released now. A creation released
// earlier in the same walk (or in the recorded run) counts as framed, so a
// child created under an owed root goes out with its edits in one run. Rows
// whose task is gone from the board are retired; rows whose task is deleted
// here stay held.
func (p *Publisher) releasable(ctx context.Context, pos sqlite.RelayPushPosition, owed []sqlite.RelayOwedRow,
	recorded []sqlite.RelayJournalEvent,
) ([]sqlite.RelayJournalEvent, error) {
	var held []sqlite.RelayOwedRow
	var ids []string
	for _, r := range owed {
		// Audit r3 N2: only a row the cursor has passed. A row past the
		// cursor goes through the ordinary decision when the batch reaches it.
		if r.State == sqlite.RelayOwedHeld && r.Seq <= pos.Seq {
			held = append(held, r)
			ids = append(ids, r.EventID)
		}
	}
	if len(held) == 0 {
		return nil, nil
	}
	if p.cfg.OnOwedEvaluation != nil {
		p.cfg.OnOwedEvaluation()
	}
	subjects, err := p.cfg.Journal.RelayOrderSubjects(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("evaluate owed relay rows: %w", err)
	}
	released := make(map[string]bool)
	for _, r := range recorded {
		released[r.Event.EventID] = true
	}
	// The ID lists carry a name of their own: the event-id guard follows
	// names within the package, so a list named release would taint every
	// release func() the lock code calls.
	var releaseIDs, retireIDs []string
	for _, r := range held {
		ev, ok := subjects[r.EventID]
		if !ok {
			continue
		}
		switch releaseVerdict(r, ev, pos.Seq, released) {
		case verdictRetire:
			retireIDs = append(retireIDs, r.EventID)
		case verdictRelease:
			releaseIDs = append(releaseIDs, r.EventID)
			released[r.EventID] = true
		case verdictHold:
		}
	}
	if err := p.cfg.Journal.RetireRelayOwed(ctx, retireIDs); err != nil {
		return nil, err
	}
	return p.cfg.Journal.ReadRelayJournalEvents(ctx, releaseIDs)
}

type releaseDecision int

const (
	verdictHold releaseDecision = iota
	verdictRelease
	verdictRetire
)

// releaseVerdict decides one held row at the cursor.
func releaseVerdict(r sqlite.RelayOwedRow, ev sqlite.RelayOrderEvent, cursor int64, released map[string]bool,
) releaseDecision {
	if ev.Gone {
		return verdictRetire
	}
	framed := func(c sqlite.RelayOrderCreation) bool {
		return c.EventID == r.EventID || (c.Seq <= cursor && c.Owed == "") || released[c.EventID]
	}
	if top, _ := lacking(ev, framed); top != nil {
		return verdictHold
	}
	if ev.OpType != string(model.OpDelete) {
		for _, l := range ev.Lines {
			if l.Own && l.Deleted {
				// A task of the row is deleted here: its other events are
				// not sent while it stays deleted, and are sent if it is
				// undeleted.
				return verdictHold
			}
		}
	}
	return verdictRelease
}

// appendRelease appends a release run in chunks of at most
// segment.AheadBound(BatchLimit), each recorded (record), appended and
// committed under the epoch before the next, starting a fresh segment unless
// the segment holds no record or holds only the recorded run being resumed
// (record is false). It returns how many
// events it appended (audit r3 N1).
func (p *Publisher) appendRelease(ctx context.Context, pass *passWriter, run []sqlite.RelayJournalEvent, record bool,
) (int, error) {
	if len(run) == 0 {
		return 0, nil
	}
	// Every new release run starts a fresh segment (FR-21 §6.2): a segment
	// that holds an earlier run is never reused, because this run's rows can
	// carry lower journal seqs and would leave the segment out of order. Only
	// the recorded run, resumed by the pass that adopts or re-sends it
	// (record is false), continues the segment that holds it.
	if pass.content != segFresh && (record || pass.content != segRelease) {
		if err := pass.w.Rotate(); err != nil {
			return 0, err
		}
	}
	bound := segment.AheadBound(p.cfg.BatchLimit)
	n := 0
	for len(run) > 0 {
		k := len(run)
		if uint64(k) > bound {
			k = int(bound) //nolint:gosec // G115: bound < len(run) here, so it fits an int
		}
		c, err := p.appendChunk(ctx, pass, run[:k], record)
		n += c
		if err != nil {
			return n, err
		}
		run = run[k:]
	}
	return n, nil
}

// appendChunk records chunk as releasing (unless it already is), appends it
// and commits it with the next_rs the append reached. A failure before the
// commit leaves the rows releasing: the next pass adopts what landed and
// sends the rest.
func (p *Publisher) appendChunk(ctx context.Context, pass *passWriter, chunk []sqlite.RelayJournalEvent, record bool,
) (int, error) {
	ids := make([]string, len(chunk))
	for i, r := range chunk {
		ids[i] = r.Event.EventID
	}
	if record {
		if err := p.cfg.Journal.MarkRelayReleasing(ctx, ids); err != nil {
			return 0, err
		}
	}
	pass.content = segRelease
	for i, r := range chunk {
		payload, err := json.Marshal(r.Event)
		if err != nil {
			return i, fmt.Errorf("encode event %s: %w", format.EventID(r.Event.EventID), err)
		}
		if _, err := pass.w.Append(payload); err != nil {
			return i, err
		}
	}
	if err := p.cfg.Journal.CommitRelayRelease(ctx, ids, pass.epoch, pass.w.NextRS()); err != nil {
		return len(chunk), err
	}
	return len(chunk), nil
}
