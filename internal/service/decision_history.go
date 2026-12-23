// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// DecisionHistoryStates lists the states a closed decision can have. An
// answered one is closed only when it requires no outcome.
func DecisionHistoryStates() []DecisionState {
	return []DecisionState{DecisionApplied, DecisionWithdrawn, DecisionSuperseded, DecisionInvalid, DecisionAnswered}
}

// historyCursor is where the next history page starts. Row and Event are the
// journal position of the first page: every page reads the closed decisions as
// they stood there, so one that closes, or closes again, between two pages is
// neither repeated nor lost (MTIX-219.68).
type historyCursor struct {
	Tag   string `json:"history"`
	Row   int64  `json:"row"`
	Event string `json:"event"`
	MS    int64  `json:"ms"`
	ID    string `json:"id"`
}

// historyTag binds a history cursor to the viewer and the filter, with both
// dates at the precision the filter compares them.
func historyTag(viewer string, f DecisionFilter) string {
	return filterTag(strings.Join([]string{viewer, exact(f.Since), exact(f.Until), f.Project, f.Query}, "\x01"), f)
}

func exact(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func (c historyCursor) encode() (string, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("encode history cursor: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// historyStart returns the journal position the pages read at and, after the
// first page, the last card already shown.
func (s *DecisionService) historyStart(ctx context.Context, cursor, tag string) (DecisionPosition, *pageKey, error) {
	if cursor == "" {
		at, err := s.store.DecisionPosition(ctx)
		if err != nil {
			return at, nil, fmt.Errorf("start decision history: %w", err)
		}
		return at, nil, nil
	}
	var c historyCursor
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || json.Unmarshal(raw, &c) != nil || c.Tag != tag {
		return DecisionPosition{}, nil, decisionFail(DecisionInvalidInput, "start again without a cursor", "cursor does not match this filter and viewer")
	}
	at := DecisionPosition{Row: c.Row, EventID: c.Event}
	held, err := s.store.HoldsDecisionPosition(ctx, at)
	if err != nil {
		return at, nil, fmt.Errorf("continue decision history: %w", err)
	}
	if !held {
		return at, nil, decisionFail(DecisionInvalidInput, "start again without a cursor", "the journal of this board was rewritten since the first page")
	}
	return at, &pageKey{c.MS, c.ID}, nil
}

// listHistory returns one page of closed decisions, latest closing time first,
// unknown time last, then id ascending. Membership, filters and order are
// those of the first page; the card itself is shown as it is now.
func (s *DecisionService) listHistory(ctx context.Context, viewer string, f DecisionFilter) (DecisionPage, error) {
	tag := historyTag(viewer, f)
	at, after, err := s.historyStart(ctx, f.Cursor, tag)
	if err != nil {
		return DecisionPage{}, err
	}
	snap, err := s.historyAt(ctx, tag, f, at, after == nil)
	if err != nil {
		return DecisionPage{}, err
	}
	page := DecisionPage{UnknownTimeLeftOut: snap.unknown, AwaitingOutcome: snap.waiting}
	limit := pageLimit(f.Limit)
	var last pageKey
	for _, k := range snap.after(after) {
		if len(page.Views) == limit {
			s.history.keep(snap)
			page.Next, err = historyCursor{Tag: tag, Row: at.Row, Event: at.EventID, MS: last.ms, ID: last.id}.encode()
			return page, err
		}
		l, lerr := s.loadByID(ctx, k.id)
		if lerr != nil {
			return DecisionPage{}, lerr
		}
		// An erasure or a new ticket number may have come after the matches
		// were read: ask the card again, so that a hit never tells what was erased.
		if then := l.asOf(at.Row); then.req == nil || !then.matchesHistory(f) {
			continue
		}
		v := s.view(l, viewer)
		if k.ms >= 0 {
			t := time.UnixMilli(k.ms).UTC()
			v.ClosedAt = &t
		}
		page.Views, last = append(page.Views, v), k
	}
	return page, nil
}

// historyAt returns the matches at the given journal position. A first page
// always reads the board; a later one uses what the first page left, if it is
// still there and no decision text was replaced since. The stamp is read before
// the cards, so that a change in between can only make the snapshot outdated.
func (s *DecisionService) historyAt(ctx context.Context, tag string, f DecisionFilter, at DecisionPosition, first bool) (historySnapshot, error) {
	now := s.cfg.Now()
	stamp, err := s.store.DecisionRewriteStamp(ctx)
	if err != nil {
		return historySnapshot{}, fmt.Errorf("read decision history: %w", err)
	}
	if !first {
		if snap, ok := s.history.find(tag, at, stamp, now); ok {
			return snap, nil
		}
	}
	snap, err := s.foldHistory(ctx, f, at)
	snap.tag, snap.at, snap.stamp, snap.made = tag, at, stamp, now
	return snap, err
}

// foldHistory folds every candidate at the given journal position. The closing
// time is not in the index, so no candidate can be skipped before its fold.
func (s *DecisionService) foldHistory(ctx context.Context, f DecisionFilter, at DecisionPosition) (historySnapshot, error) {
	var snap historySnapshot
	ids, err := s.store.ListDecisionIDs(ctx, f)
	if err != nil {
		return snap, fmt.Errorf("list decision history: %w", err)
	}
	for _, id := range ids {
		l, lerr := s.loadByID(ctx, id)
		if lerr != nil {
			return snap, lerr
		}
		if l = l.asOf(at.Row); l.req == nil || !l.matchesHistory(f) {
			continue
		}
		closed, waits := l.closed()
		if waits {
			snap.waiting++
		}
		if !closed || (f.State != "" && string(l.card.State) != f.State) {
			continue
		}
		k := pageKey{l.closingMillis(), id}
		switch dated := !f.Since.IsZero() || !f.Until.IsZero(); {
		case dated && k.ms < 0:
			snap.unknown++
		case f.closedWithin(k.ms):
			snap.keys = append(snap.keys, k)
		}
	}
	slices.SortFunc(snap.keys, comparePageKeys)
	return snap, nil
}

// closedWithin compares the closing time with both inclusive bounds at their
// full precision: a bound inside a millisecond is not rounded to it.
func (f DecisionFilter) closedWithin(ms int64) bool {
	closed := time.UnixMilli(ms)
	return (f.Since.IsZero() || !closed.Before(f.Since)) && (f.Until.IsZero() || !closed.After(f.Until))
}

// asOf is the card without the events and deletes past the journal row. Its
// req is nil when the request itself came later.
func (l loaded) asOf(row int64) loaded {
	lateEvent := func(e DecisionFoldEvent) bool { return l.rec.Rows[e.ID] > row }
	lateDelete := func(d DecisionDelete) bool { return d.Row > row }
	if !slices.ContainsFunc(l.rec.Events, lateEvent) && !slices.ContainsFunc(l.rec.Scope, lateEvent) && !slices.ContainsFunc(l.rec.Deletes, lateDelete) {
		return l
	}
	l.rec.Events = slices.DeleteFunc(slices.Clone(l.rec.Events), lateEvent)
	l.rec.Scope = slices.DeleteFunc(slices.Clone(l.rec.Scope), lateEvent)
	l.rec.Deletes = slices.DeleteFunc(slices.Clone(l.rec.Deletes), lateDelete)
	l.req, l.card = foldRecord(l.rec)
	return l
}

// closed reports whether nothing more is expected on the card, and whether it
// is answered but still waits for its outcome.
func (l loaded) closed() (closed, waits bool) {
	switch l.card.State {
	case DecisionApplied, DecisionWithdrawn, DecisionSuperseded, DecisionInvalid:
		return true, false
	case DecisionAnswered:
		waits = l.req.Payload.DecisionRequest != nil && l.req.Payload.RequiresOutcome
		return !waits, waits
	}
	return false, false
}

// closingMillis is the earliest time written in an event that closed the card,
// so every copy of the board gives the same one; -1 when none can be read. The
// local first-seen time would differ between copies (see closingSeen).
func (l loaded) closingMillis() int64 {
	var ids []string
	switch l.card.State {
	case DecisionApplied, DecisionWithdrawn:
		ids = l.closingFacts()
	case DecisionSuperseded:
		ids = l.card.SupersededBy
	case DecisionAnswered:
		ids = []string{l.card.EffectiveAnswer}
	case DecisionInvalid:
		if l.card.InvalidReason == "ticket_deleted" {
			ids = l.ticketDeletes()
		}
	}
	earliest := int64(-1)
	for _, id := range ids {
		if ms, ok := decisionEventMillis(id); ok && (earliest < 0 || ms < earliest) {
			earliest = ms
		}
	}
	return earliest
}

// ticketDeletes lists the deletes that hit this card's own ticket. The record
// also holds those of the tickets of other requests in its scope.
func (l loaded) ticketDeletes() []string {
	var ids []string
	for _, d := range l.rec.Deletes {
		if hit, _ := DecisionTicketDeleted(l.req.Payload.Ticket, []DecisionDelete{d}); hit {
			ids = append(ids, d.EventID)
		}
	}
	return ids
}

// matchesHistory applies the filters that do not depend on the closing time.
func (l loaded) matchesHistory(f DecisionFilter) bool {
	req := l.req.Payload.DecisionRequest
	if f.Key != "" && (req == nil || req.Key != f.Key) {
		return false
	}
	if f.Project != "" {
		cut := strings.LastIndexByte(l.rec.NodeID, '-')
		if cut < 0 || l.rec.NodeID[:cut] != f.Project {
			return false
		}
	}
	return f.Query == "" || l.mentions(f.Query)
}

// mentions looks for the query in the question and in the option, input and
// note of each answer the card shows. An erased or unreadable event is never
// searched: a hit would tell what it said.
func (l loaded) mentions(query string) bool {
	req := l.req.Payload.DecisionRequest
	if req == nil || l.req.invalidReason() != "" {
		return false
	}
	query = strings.ToLower(query)
	found := func(text string) bool { return strings.Contains(strings.ToLower(text), query) }
	if found(req.Question) {
		return true
	}
	labels := make(map[string]string, len(req.Options))
	for _, o := range req.Options {
		labels[o.ID] = o.Label
	}
	valid := l.validAnswers()
	return slices.ContainsFunc(l.rec.Events, func(e DecisionFoldEvent) bool {
		a, ok := valid[e.ID]
		return ok && !e.Redacted && slices.ContainsFunc([]string{a.option, labels[a.option], a.input, a.note}, found)
	})
}
