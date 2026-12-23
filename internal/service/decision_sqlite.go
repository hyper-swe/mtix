// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// SQLiteDecisionStore implements DecisionStore over the sqlite journal. It
// only maps data between the store and the service types; every rule lives in
// DecisionService (CLAUDE.md layering).
type SQLiteDecisionStore struct{ st *sqlite.Store }

// NewSQLiteDecisionStore wraps an open store.
func NewSQLiteDecisionStore(st *sqlite.Store) *SQLiteDecisionStore {
	return &SQLiteDecisionStore{st: st}
}

var _ DecisionStore = (*SQLiteDecisionStore)(nil)

func mapSQLiteDecisionErr(err error) error {
	switch {
	case errors.Is(err, sqlite.ErrDecisionAmbiguous):
		var amb *sqlite.DecisionAmbiguousError
		if errors.As(err, &amb) {
			return &AmbiguousDecisionError{ShortIDs: amb.ShortIDs}
		}
		return ErrDecisionAmbiguous
	case errors.Is(err, sqlite.ErrDecisionRequestChanged):
		return staleConfirmationConflict()
	case errors.Is(err, sqlite.ErrDecisionFenceMoved):
		return ErrDecisionFenceMoved
	case errors.Is(err, model.ErrNotFound):
		return fmt.Errorf("%w: %w", ErrDecisionNotFound, err)
	}
	return err
}

// ResolveDecision implements DecisionStore.
func (a *SQLiteDecisionStore) ResolveDecision(ctx context.Context, ref string) (string, error) {
	id, err := a.st.ResolveDecisionRef(ctx, ref)
	return id, mapSQLiteDecisionErr(err)
}

// LoadDecision implements DecisionStore.
func (a *SQLiteDecisionStore) LoadDecision(ctx context.Context, id string) (DecisionRecord, error) {
	j, err := a.st.LoadDecisionJournal(ctx, id)
	if err != nil {
		return DecisionRecord{}, mapSQLiteDecisionErr(err)
	}
	rec := DecisionRecord{requestBody: j.RequestBody, ID: id, NodeID: j.NodeID, LocalWrites: j.LocalWrites, FirstSeen: j.FirstSeen, DeleteSeen: j.DeleteSeen,
		BaselineAt: j.BaselineAt, Rebuilding: j.Rebuilding, TicketMissing: j.TicketMissing, Rows: make(map[string]int64, len(j.Events)+len(j.Scope))}
	rec.LocalProofs = make(map[string]DecisionProof, len(j.LocalProofs))
	for id, p := range j.LocalProofs {
		rec.LocalProofs[id] = DecisionProof(p)
	}
	for _, e := range j.Events {
		rec.Rows[e.EventID] = e.Row
		d, derr := model.DecodeDecision(e.Decision, e.Author, false)
		rec.Events = append(rec.Events, NewDecisionFoldEvent(model.SyncEvent{EventID: e.EventID, AuthorID: e.Author}, e.To, d, derr))
	}
	for _, e := range j.Scope { // MTIX-219.41
		rec.Rows[e.EventID] = e.Row
		d, derr := model.DecodeDecision(e.Decision, e.Author, false)
		rec.Scope = append(rec.Scope, NewDecisionFoldEvent(model.SyncEvent{EventID: e.EventID, AuthorID: e.Author}, e.To, d, derr))
	}
	for _, d := range append(j.Deletes, j.ScopeDeletes...) {
		rec.Deletes = append(rec.Deletes, DecisionDelete{UID: d.UID, NodeID: d.NodeID, Path: d.Path, Cascade: d.Cascade, EventID: d.EventID, Author: d.Author, Row: d.Row})
	}
	for _, k := range j.Acks {
		rec.Acks = append(rec.Acks, DecisionAck{By: k.By, Kind: k.Kind, At: k.At})
	}
	return rec, nil
}

// FindDecisionByKey implements DecisionStore.
func (a *SQLiteDecisionStore) FindDecisionByKey(ctx context.Context, author, key string) ([]DecisionKeyHit, error) {
	rows, err := a.st.FindDecisionEventsByKey(ctx, author, key)
	hits := make([]DecisionKeyHit, 0, len(rows))
	for _, r := range rows {
		hits = append(hits, DecisionKeyHit{EventID: r.EventID, Kind: r.Kind, PayloadSHA256: r.PayloadSHA256, DecisionID: r.DecisionID})
	}
	return hits, err
}

// DecisionsByKey implements DecisionStore.
func (a *SQLiteDecisionStore) DecisionsByKey(ctx context.Context, asker, key string) ([]string, error) {
	return a.st.DecisionIDsByKey(ctx, asker, key)
}

// ListDecisionIDs implements DecisionStore.
func (a *SQLiteDecisionStore) ListDecisionIDs(ctx context.Context, f DecisionFilter) ([]string, error) {
	return a.st.ListDecisionRequestIDs(ctx, f.Addressee, f.Asker, f.Category)
}

// CountDecisionsRaised implements DecisionStore.
func (a *SQLiteDecisionStore) CountDecisionsRaised(ctx context.Context, asker string, since time.Time) (int, error) {
	return a.st.CountDecisionRequestsSince(ctx, asker, since)
}

// CatchUpDecisionIndex implements DecisionStore.
func (a *SQLiteDecisionStore) CatchUpDecisionIndex(ctx context.Context) error {
	return a.st.CatchUpDecisionIndex(ctx)
}

// RecordDecisionAck implements DecisionStore.
func (a *SQLiteDecisionStore) RecordDecisionAck(ctx context.Context, id, by, kind string, at time.Time, fence *DecisionFence) error {
	return mapSQLiteDecisionErr(a.st.RecordDecisionAck(ctx, id, by, kind, at, sqliteFence(fence)))
}

// DecisionFenceToken implements DecisionStore.
func (a *SQLiteDecisionStore) DecisionFenceToken(ctx context.Context) (DecisionFence, error) {
	f, err := a.st.DecisionFenceToken(ctx)
	return DecisionFence{Rowid: f.Rowid, JournalTail: f.JournalTail, Rebuilt: f.Rebuilt}, err
}

// DecisionPosition implements DecisionStore.
func (a *SQLiteDecisionStore) DecisionPosition(ctx context.Context) (DecisionPosition, error) {
	p, err := a.st.DecisionPosition(ctx)
	return DecisionPosition(p), err
}

// HoldsDecisionPosition implements DecisionStore.
func (a *SQLiteDecisionStore) HoldsDecisionPosition(ctx context.Context, p DecisionPosition) (bool, error) {
	return a.st.HoldsDecisionPosition(ctx, sqlite.DecisionPosition(p))
}

// DecisionRewriteStamp implements DecisionStore.
func (a *SQLiteDecisionStore) DecisionRewriteStamp(ctx context.Context) (string, error) {
	return a.st.DecisionRewriteStamp(ctx)
}

func sqliteFence(f *DecisionFence) *sqlite.DecisionFence {
	if f == nil {
		return nil
	}
	return &sqlite.DecisionFence{Rowid: f.Rowid, JournalTail: f.JournalTail, Rebuilt: f.Rebuilt, Authors: f.Authors, Watch: f.Watch}
}

// WriteDecision implements DecisionStore.
func (a *SQLiteDecisionStore) WriteDecision(ctx context.Context, w DecisionWrite) (DecisionWriteResult, error) {
	res, err := a.st.WriteDecisionComment(ctx, sqlite.DecisionCommentWrite{
		TicketID: w.TicketID, Target: w.Target, Author: w.Author, To: w.To, Hop: w.Hop,
		CheckRequest: w.CheckRequest, AckAgent: w.AckAgent, AckEvent: w.AckEvent,
		Fence: sqliteFence(w.Fence), RequestSHA256: w.RequestSHA256,
		Build: func(b sqlite.DecisionCommentBuild) (sqlite.DecisionCommentBuilt, error) {
			deletes := make([]DecisionDelete, 0, len(b.Deletes))
			for _, d := range b.Deletes {
				deletes = append(deletes, DecisionDelete{UID: d.UID, NodeID: d.NodeID, Path: d.Path, Cascade: d.Cascade})
			}
			built, err := w.Build(DecisionBuild{Ticket: b.Ticket, Deletes: deletes, EventID: b.EventID})
			return sqlite.DecisionCommentBuilt{Payload: built.Payload, Body: built.Body, Existing: built.Existing}, err
		},
	})
	return DecisionWriteResult{EventID: res.EventID, Existing: res.Existing}, mapSQLiteDecisionErr(err)
}

// DecisionIndexStale checks the journal without catching up or rebuilding.
func (a *SQLiteDecisionStore) DecisionIndexStale(ctx context.Context) (bool, error) {
	return a.st.DecisionIndexStale(ctx)
}

func (a *SQLiteDecisionStore) plainReplyAt(ctx context.Context, id string) (*time.Time, error) {
	return a.st.PlainReplyAt(ctx, id)
}

// LegacyList reads a complete window before filtering by recipient, since
// the replies which remove entries are addressed in the opposite direction.
func (a *SQLiteDecisionStore) LegacyList(ctx context.Context, now time.Time, window time.Duration, to string) ([]LegacyDecision, error) {
	if window <= 0 {
		window = DefaultLegacyWindow
	}
	rows, err := a.st.AddressedCommentsSince(ctx, now.Add(-window))
	if err != nil {
		return nil, fmt.Errorf("list legacy decisions: %w", err)
	}
	comments := make([]LegacyComment, 0, len(rows))
	for _, r := range rows {
		comments = append(comments, LegacyComment{EventID: r.EventID, Ticket: r.NodeID, Author: r.Author, To: r.To, Body: r.Body, At: r.At, HasDecision: r.HasDecision})
	}
	var result []LegacyDecision
	for _, entry := range LegacyDecisions(comments, now, window) {
		if to == "" || entry.To == to {
			result = append(result, entry)
		}
	}
	return result, nil
}

// CheckDecisionRead rejects an incomplete initial projection without writing.
func (a *SQLiteDecisionStore) CheckDecisionRead(ctx context.Context) error {
	return a.st.CheckDecisionRead(ctx)
}

func (s *DecisionService) checkDecisionRead(ctx context.Context) error {
	if store, ok := s.store.(interface{ CheckDecisionRead(context.Context) error }); ok {
		return store.CheckDecisionRead(ctx)
	}
	return nil
}
