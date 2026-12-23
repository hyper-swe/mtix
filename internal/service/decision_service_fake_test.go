// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
)

type fakeAck struct {
	id, by, kind string
	at           time.Time
}

// fakeDecisionStore is an in-memory DecisionStore: it numbers events like
// UUIDv7 ids, decodes what the service built and keeps what it was asked.
type fakeDecisionStore struct {
	// fenceAlwaysMoves makes every write refuse with ErrDecisionFenceMoved;
	// writeCalls counts write attempts (MTIX-219.46).
	fenceAlwaysMoves bool
	writeCalls       int
	events           []DecisionFoldEvent
	writes           []DecisionWrite
	acks             []fakeAck
	deleted          bool
	seq              int
	// ms is the UUIDv7 millisecond of the next id (0 = default); override
	// forces the next id (for non-v7 ids).
	ms       int64
	override string
	// presentation facts handed to LoadDecision
	local         map[string]string
	firstSeen     map[string]time.Time
	deleteSeen    *time.Time
	baseline      *time.Time
	rebuilding    bool
	ticketMissing bool
	// nodeID is the ticket of every card; deleteID and deleteRow name the
	// delete event; rewritten makes every journal position invalid (MTIX-219.68).
	nodeID, deleteID string
	deleteRow        int64
	rewritten        bool
	// rewrites counts the journal texts replaced in place; indexStale says the
	// index has not caught up with one of them yet (MTIX-219.68).
	rewrites   int
	indexStale bool
	// loads and lists count the reads a page makes (MTIX-219.68).
	loads, lists atomic.Int64
}

const defaultMS = int64(0x019000000000)

func (f *fakeDecisionStore) nextID() string {
	f.seq++
	if f.override != "" {
		id := f.override
		f.override = ""
		return id
	}
	ms := f.ms
	if ms == 0 {
		ms = defaultMS
	}
	return fmt.Sprintf("%08x-%04x-7000-8000-%012d", ms>>16, ms&0xffff, f.seq)
}

func (f *fakeDecisionStore) ResolveDecision(_ context.Context, ref string) (string, error) {
	var hits []string
	for _, e := range f.events {
		if e.Payload.Kind == "request" && (e.ID == ref || DecisionShortID(e.ID) == ref || (len(ref) >= 8 && strings.HasPrefix(e.ID, ref))) {
			hits = append(hits, e.ID)
		}
	}
	switch len(hits) {
	case 0:
		return "", ErrDecisionNotFound
	case 1:
		return hits[0], nil
	default:
		return "", ErrDecisionAmbiguous
	}
}

func (f *fakeDecisionStore) LoadDecision(_ context.Context, id string) (DecisionRecord, error) {
	f.loads.Add(1)
	rec := DecisionRecord{ID: id}
	for _, e := range f.events {
		supersedes := e.Payload.DecisionRequest != nil && slices.Contains(e.Payload.Supersedes, id)
		if e.ID == id || supersedes || (e.Payload.Kind != "request" && e.Payload.Target == id) {
			rec.Events = append(rec.Events, e)
		}
	}
	if len(rec.Events) == 0 {
		return rec, ErrDecisionNotFound
	}
	if f.deleted {
		rec.Deletes = []DecisionDelete{{UID: "uid-T-1", NodeID: "T-1", EventID: f.deleteID, Row: f.deleteRow}}
	}
	rec.NodeID, rec.Rows = f.nodeID, map[string]int64{}
	for i, e := range f.events {
		rec.Rows[e.ID] = int64(i + 1)
	}
	rec.LocalWrites, rec.FirstSeen, rec.DeleteSeen = f.local, f.firstSeen, f.deleteSeen
	// A local write of the fake carries its proof, as the store's does.
	rec.LocalProofs = map[string]DecisionProof{}
	var request string
	for _, e := range rec.Events {
		if e.ID == id {
			request = e.PayloadSHA256
		}
	}
	for _, e := range rec.Events {
		if _, ok := f.local[e.ID]; ok {
			rec.LocalProofs[e.ID] = DecisionProof{DecisionSHA256: e.PayloadSHA256, RequestSHA256: request}
		}
	}
	rec.BaselineAt, rec.Rebuilding, rec.TicketMissing = f.baseline, f.rebuilding, f.ticketMissing
	for _, a := range f.acks {
		if a.id == id {
			rec.Acks = append(rec.Acks, DecisionAck{By: a.by, Kind: a.kind, At: a.at})
		}
	}
	return rec, nil
}

func (f *fakeDecisionStore) FindDecisionByKey(_ context.Context, author, key string) (hits []DecisionKeyHit, _ error) {
	for _, e := range f.events {
		if e.Author == author && e.Payload.RequestKey == key {
			id := e.Payload.Target
			if e.Payload.Kind == "request" {
				id = e.ID
			}
			hits = append(hits, DecisionKeyHit{EventID: e.ID, Kind: e.Payload.Kind, PayloadSHA256: e.PayloadSHA256, DecisionID: id})
		}
	}
	return hits, nil
}

func (f *fakeDecisionStore) DecisionsByKey(_ context.Context, asker, key string) (ids []string, _ error) {
	for _, e := range f.events {
		if e.Payload.Kind == "request" && e.Author == asker && e.Payload.DecisionRequest != nil && e.Payload.Key == key {
			ids = append(ids, e.ID)
		}
	}
	return ids, nil
}

func (f *fakeDecisionStore) ListDecisionIDs(_ context.Context, flt DecisionFilter) (ids []string, _ error) {
	f.lists.Add(1)
	for _, e := range f.events {
		if e.Payload.Kind == "request" && (flt.Addressee == "" || e.To == flt.Addressee) {
			ids = append(ids, e.ID)
		}
	}
	return ids, nil
}

func (f *fakeDecisionStore) WriteDecision(_ context.Context, w DecisionWrite) (DecisionWriteResult, error) {
	f.writeCalls++
	if f.fenceAlwaysMoves {
		return DecisionWriteResult{}, ErrDecisionFenceMoved
	}
	id := f.nextID()
	ticket := model.DecisionTicket{UID: "uid-" + w.TicketID, Ancestors: []string{}, Paths: []string{w.TicketID}, PathMatch: []bool{true}}
	build := DecisionBuild{Ticket: ticket, EventID: id}
	if f.deleted {
		build.Deletes = []DecisionDelete{{UID: ticket.UID, NodeID: w.TicketID}}
	}
	built, err := w.Build(build)
	if err != nil {
		return DecisionWriteResult{}, err
	}
	if built.Existing != "" {
		return DecisionWriteResult{EventID: built.Existing, Existing: true}, nil
	}
	d, derr := model.DecodeDecision(built.Payload, w.Author, false)
	f.events = append(f.events, NewDecisionFoldEvent(model.SyncEvent{EventID: id, AuthorID: w.Author}, w.To, d, derr))
	f.writes = append(f.writes, w)
	if f.local == nil {
		f.local = map[string]string{}
	}
	f.local[id] = w.Author
	return DecisionWriteResult{EventID: id}, nil
}

func (f *fakeDecisionStore) CatchUpDecisionIndex(context.Context) error { return nil }

func (f *fakeDecisionStore) DecisionFenceToken(context.Context) (DecisionFence, error) {
	return DecisionFence{}, nil
}

func (f *fakeDecisionStore) DecisionPosition(context.Context) (DecisionPosition, error) {
	return DecisionPosition{Row: int64(len(f.events)), EventID: "tail"}, nil
}

func (f *fakeDecisionStore) HoldsDecisionPosition(_ context.Context, p DecisionPosition) (bool, error) {
	return !f.rewritten && p.EventID == "tail", nil
}

// DecisionRewriteStamp follows the store: empty while the index is stale.
func (f *fakeDecisionStore) DecisionRewriteStamp(context.Context) (string, error) {
	if f.indexStale {
		return "", nil
	}
	return fmt.Sprintf("rebuild-%d", f.rewrites), nil
}

func (f *fakeDecisionStore) CountDecisionsRaised(_ context.Context, asker string, _ time.Time) (n int, _ error) {
	for _, e := range f.events {
		if e.Payload.Kind == "request" && e.Author == asker {
			n++
		}
	}
	return n, nil
}

func (f *fakeDecisionStore) RecordDecisionAck(_ context.Context, id, by, kind string, at time.Time, _ *DecisionFence) error {
	f.writeCalls++
	if f.fenceAlwaysMoves {
		return ErrDecisionFenceMoved
	}
	f.acks = append(f.acks, fakeAck{id, by, kind, at})
	return nil
}

var testNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func newTestDecisionService(t *testing.T) (*DecisionService, *fakeDecisionStore) {
	t.Helper()
	st := &fakeDecisionStore{}
	svc, err := NewDecisionService(st, DecisionConfig{
		Now:         func() time.Time { return testNow },
		Hop:         func(string) int64 { return 4 },
		RequireLink: func(category string) bool { return category == "gate-2" },
	})
	require.NoError(t, err)
	return svc, st
}

func baseRequest() model.DecisionRequest {
	return model.DecisionRequest{
		Question: "Merge it?", Asker: model.DecisionActor{Kind: "agent"}, AnswerableBy: "user", RequiresOutcome: true,
		Options: []model.DecisionOption{
			{ID: "approve", Label: "approve"},
			{ID: "directive", Label: "directive", Input: &model.DecisionInput{Type: "text", Required: true}},
			{ID: "amend", Label: "amend", NoteRequired: true},
		},
		Links: []model.DecisionLink{{Kind: "review", URL: "http://127.0.0.1:7300/r", Required: true, OpenBeforeAnswer: true}},
	}
}

// seed stores a request as author "agent-a" addressed to "founder".
func seed(t *testing.T, st *fakeDecisionStore, mutate func(*model.DecisionRequest)) string {
	t.Helper()
	r := baseRequest()
	if mutate != nil {
		mutate(&r)
	}
	r.Ticket = model.DecisionTicket{UID: "uid-T-1", Ancestors: []string{}, Paths: []string{"T-1"}, PathMatch: []bool{true}}
	return seedEvent(t, st, "agent-a", "founder", model.DecisionPayload{DecisionHeader: model.DecisionHeader{V: 1, Kind: "request", RequestKey: fmt.Sprintf("rk-%d", st.seq+1)}, DecisionRequest: &r})
}

func seedEvent(t *testing.T, st *fakeDecisionStore, author, to string, p model.DecisionPayload) string {
	t.Helper()
	raw, err := json.Marshal(p)
	require.NoError(t, err)
	id := st.nextID()
	d, derr := model.DecodeDecision(raw, author, false)
	st.events = append(st.events, NewDecisionFoldEvent(model.SyncEvent{EventID: id, AuthorID: author}, to, d, derr))
	return id
}

func seedAnswer(t *testing.T, st *fakeDecisionStore, author, target, option, note string) string {
	t.Helper()
	a := model.DecisionAnswer{Option: option, Note: note, InputValue: inputFor(option), Decider: model.DecisionActor{Kind: "user"}, Channel: "cli-tty", OpenedLinks: []int{0}}
	return seedEvent(t, st, author, "agent-a", model.DecisionPayload{DecisionHeader: model.DecisionHeader{V: 1, Kind: "answer", RequestKey: "ak-" + author + strings.ReplaceAll(note, " ", "-")}, Target: target, DecisionAnswer: &a})
}

func inputFor(option string) string {
	if option == "directive" {
		return "do it"
	}
	return ""
}

func okAnswer(option string) model.DecisionAnswer {
	return model.DecisionAnswer{Option: option, InputValue: inputFor(option), Note: "ok", Decider: model.DecisionActor{Kind: "user"}, Channel: "cli-tty", OpenedLinks: []int{0}}
}
