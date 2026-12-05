// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// adoption is what a restart learned about records the medium already
// holds past the cursor: the FR-21 §6.2 window between the append and
// the cursor advance. The journal rows they correspond to are verified
// by content, so they are neither republished nor skipped unseen.
//
// What the medium is compared with is the publish sequence (FR-21 §6.2a item
// 3, MTIX-112.17.16.37.2): the release run recorded as releasing, in its
// recorded order, then the journal events after the cursor that are not owed
// (held, releasing or retired). run is the adopted part of the first, rows
// the adopted part of the second; runNextRS is the relay sequence after the
// last adopted release record.
type adoption struct {
	run       []sqlite.RelayJournalEvent
	runNextRS uint64
	rows      []sqlite.RelayJournalEvent
}

// verifier returns the writer's AdoptAhead hook. It accepts the medium's
// extra records only when they are, record for record, the next events of the
// publish sequence. A disagreement is reported with segment.ErrAheadMismatch,
// which leaves the writer's RELAY_PEER_ID_CONFLICT refusal in force; a
// failure to read the journal is returned as itself, because it says nothing
// about a second writer.
func (a *adoption) verifier(ctx context.Context, j Journal, afterSeq int64) func([]segment.Record) error {
	return func(ahead []segment.Record) error {
		seq, err := publishSequence(ctx, j, afterSeq, len(ahead))
		if err != nil {
			return err
		}
		if len(seq.events) < len(ahead) {
			return fmt.Errorf("%w: the medium holds %d records past the cursor but the journal has %d events in the publish sequence",
				segment.ErrAheadMismatch, len(ahead), len(seq.events))
		}
		for i, rec := range ahead {
			if err := sameEvent(rec, seq.events[i]); err != nil {
				return err
			}
		}
		if n := min(len(ahead), seq.runLen); n > 0 {
			a.run, a.runNextRS = seq.events[:n], ahead[n-1].RS+1
		}
		if len(ahead) > seq.runLen {
			a.rows = seq.events[seq.runLen:len(ahead)]
		}
		return nil
	}
}

// sequence is the publish sequence a restart expects after the cursor.
type sequence struct {
	events []sqlite.RelayJournalEvent
	runLen int
}

// publishSequence reads the first want events of the publish sequence: the
// recorded release run, then the journal rows after afterSeq that are not
// owed, skipping the owed ones the journal read returns (audit r3 N4).
func publishSequence(ctx context.Context, j Journal, afterSeq int64, want int) (sequence, error) {
	var s sequence
	owed, err := j.ReadRelayOwed(ctx)
	if err != nil {
		return s, fmt.Errorf("read the owed relay rows to verify the records past the cursor: %w", err)
	}
	owedIDs := make(map[string]bool, len(owed))
	var run []string
	for _, o := range owed {
		owedIDs[o.EventID] = true
		if o.State == sqlite.RelayOwedReleasing {
			run = append(run, o.EventID)
		}
	}
	if s.events, err = j.ReadRelayJournalEvents(ctx, run); err != nil {
		return s, fmt.Errorf("read the recorded release run to verify the records past the cursor: %w", err)
	}
	s.runLen = len(s.events)
	rows, err := j.ReadRelayJournalSince(ctx, afterSeq, want+len(owed))
	if err != nil {
		return s, fmt.Errorf("read the journal to verify them: %w", err)
	}
	for _, r := range rows {
		if !owedIDs[r.Event.EventID] {
			s.events = append(s.events, r)
		}
	}
	return s, nil
}

// decodeExact decodes one JSON value keeping numbers as their literal
// text, so integers beyond 2^53 compare exactly instead of through a
// float64.
func decodeExact(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	// More() is false before a closing ] or }, so it cannot tell the end
	// of input from stray closers; only an EOF token can (FR-21 §6.2a
	// item 3: nothing but whitespace may follow the value).
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing data after the JSON value")
	}
	return v, nil
}

// sameEvent compares a medium record's payload with the journal event
// it should be, by decoded content so a change in field order between
// builds is not mistaken for a different event. The event id is
// rendered with format.EventID, never raw.
func sameEvent(rec segment.Record, row sqlite.RelayJournalEvent) error {
	want, err := json.Marshal(row.Event)
	if err != nil {
		return fmt.Errorf("encode the journal event %s (journal seq %d): %w", format.EventID(row.Event.EventID), row.Seq, err)
	}
	got, err := decodeExact(rec.Payload)
	if err != nil {
		return fmt.Errorf("%w: record at rs %d is not an event (expected journal seq %d, event %s): %w",
			segment.ErrAheadMismatch, rec.RS, row.Seq, format.EventID(row.Event.EventID), err)
	}
	exp, err := decodeExact(want)
	if err != nil {
		return fmt.Errorf("decode the journal event %s (journal seq %d): %w", format.EventID(row.Event.EventID), row.Seq, err)
	}
	if !reflect.DeepEqual(got, exp) {
		return fmt.Errorf("%w: record at rs %d differs from the journal event at that position (journal seq %d, event %s)",
			segment.ErrAheadMismatch, rec.RS, row.Seq, format.EventID(row.Event.EventID))
	}
	return nil
}

// fastForward commits the adopted records, which are already on the medium,
// and returns what is still to publish. An adopted release prefix is committed
// with CommitRelayRelease at the relay sequence after its last record and is
// never sent again (audit r3 N4); only adopted journal rows move the cursor.
func (p *Publisher) fastForward(ctx context.Context, a *adoption, pos sqlite.RelayPushPosition, plan releasePlan,
	rows []sqlite.RelayJournalEvent, pass *passWriter,
) (releasePlan, []sqlite.RelayJournalEvent, error) {
	if n := len(a.run); n > 0 {
		ids := make([]string, n)
		for i, r := range a.run {
			ids[i] = r.Event.EventID
		}
		if err := p.cfg.Journal.CommitRelayRelease(ctx, ids, pos.PubEpoch, a.runNextRS); err != nil {
			return plan, nil, err
		}
		plan.recorded = plan.recorded[min(n, len(plan.recorded)):]
		pass.content = segRelease
	}
	if len(a.rows) == 0 {
		return plan, rows, nil
	}
	last := a.rows[len(a.rows)-1]
	if err := p.cfg.Journal.AdvanceRelayPushCursor(ctx, last.Seq, pass.w.NextRS()); err != nil {
		return plan, nil, err
	}
	pass.content, pass.cursor = segOther, last.Seq
	remaining := make([]sqlite.RelayJournalEvent, 0, len(rows))
	for _, row := range rows {
		if row.Seq > last.Seq {
			remaining = append(remaining, row)
		}
	}
	return plan, remaining, nil
}
