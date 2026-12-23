// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// MTIX-219.23 (ADR-008 section 5.5): the closing author of a card, as declared.

func closedByOf(events []DecisionFoldEvent, deletes ...DecisionDelete) (*DecisionClosedBy, DecisionFoldCard) {
	rec := DecisionRecord{ID: "r", Events: events, Deletes: deletes}
	req, c := foldRecord(rec)
	return loaded{rec: rec, req: req, card: c}.closedBy(), c
}

func foldWithdraw(id, author string) DecisionFoldEvent {
	e := foldEvent(id, author, "withdraw")
	e.Payload.DecisionWithdraw = &model.DecisionWithdraw{ReasonCode: "no_longer_needed"}
	return e
}

func foldReplacement(id, uid string) DecisionFoldEvent {
	e := foldRequest(id)
	e.Payload.Key, e.Payload.Supersedes = "k", []string{"r"}
	e.Payload.Ticket.UID, e.Payload.Ticket.Paths = uid, []string{"P-" + uid}
	return e
}

func keyedRequest() DecisionFoldEvent {
	e := foldRequest("r")
	e.Payload.Key = "k"
	return e
}

func echoOf(e DecisionFoldEvent, id string) DecisionFoldEvent {
	e.ID = id
	return e
}

func malformedRequest(cause error) DecisionFoldEvent {
	e := foldRequest("r")
	e.DecodeErr = cause
	return e
}

func knownCloser(how, author string, ids ...string) *DecisionClosedBy {
	return &DecisionClosedBy{How: how, Status: "known", Author: &author, EventIDs: ids}
}

func unknownCloser(how string, ids ...string) *DecisionClosedBy {
	if ids == nil {
		ids = []string{}
	}
	return &DecisionClosedBy{How: how, Status: "unknown", EventIDs: ids}
}

func uidDelete(id, author string) DecisionDelete {
	return DecisionDelete{EventID: id, Author: author, UID: "uid", NodeID: "T-1"}
}

func TestDecisionClosedBy_ReplyStates(t *testing.T) {
	a, b := foldAnswer("a", "yes"), foldAnswer("b", "no")
	apply := foldOutcome("o", "applied", "a")
	elsewhere := foldOutcome("x", "applied", "a")
	elsewhere.Payload.Target = "another-card"
	forged := foldOutcome("f", "applied", "a")
	forged.Author = "mallory"
	redacted := foldRequest("r")
	redacted.Redacted = true
	for _, tc := range []struct {
		name   string
		state  DecisionState
		want   *DecisionClosedBy
		events []DecisionFoldEvent
	}{
		{"open", DecisionOpen, nil, []DecisionFoldEvent{foldRequest("r")}},
		{"answered", DecisionAnswered, nil, []DecisionFoldEvent{foldRequest("r"), a}},
		{"conflicted", DecisionConflicted, nil, []DecisionFoldEvent{foldRequest("r"), a, b}},
		{"applied names the asker, not the answerer", DecisionApplied, knownCloser("applied", "asker", "o"),
			[]DecisionFoldEvent{foldRequest("r"), a, apply}},
		{"repeated applied outcomes are all listed", DecisionApplied, knownCloser("applied", "asker", "o", "o2"),
			[]DecisionFoldEvent{foldRequest("r"), a, foldOutcome("o2", "applied", "a"), apply}},
		{"an applied outcome of another answer is not listed", DecisionApplied, knownCloser("applied", "asker", "o"),
			[]DecisionFoldEvent{foldRequest("r"), a, b, foldOutcome("p", "applied", "b"), apply}},
		{"echoes count once", DecisionApplied, knownCloser("applied", "asker", "o"),
			[]DecisionFoldEvent{foldRequest("r"), a, echoOf(a, "a9"), echoOf(apply, "o9"), apply}},
		{"an outcome can name an echo of the pinned answer", DecisionApplied, knownCloser("applied", "asker", "o"),
			[]DecisionFoldEvent{foldRequest("r"), a, echoOf(a, "a9"), foldOutcome("o", "applied", "a9")}},
		{"an outcome of another card is not listed", DecisionApplied, knownCloser("applied", "asker", "o"),
			[]DecisionFoldEvent{foldRequest("r"), a, apply, elsewhere}},
		{"a refusal after the pin does not close", DecisionApplied, knownCloser("applied", "asker", "o"),
			[]DecisionFoldEvent{foldRequest("r"), a, apply, foldOutcome("n", "refused", "a", "a")}},
		{"applied and withdrawn is applied", DecisionApplied, knownCloser("applied", "asker", "o"),
			[]DecisionFoldEvent{foldRequest("r"), a, apply, foldWithdraw("w", "asker")}},
		{"a forged outcome closes nothing", DecisionAnswered, nil, []DecisionFoldEvent{foldRequest("r"), a, forged}},
		{"a forged outcome is not listed", DecisionApplied, knownCloser("applied", "asker", "o"),
			[]DecisionFoldEvent{foldRequest("r"), a, apply, forged}},
		{"withdrawn", DecisionWithdrawn, knownCloser("withdrawn", "asker", "w"),
			[]DecisionFoldEvent{foldRequest("r"), a, foldWithdraw("w", "asker"), foldWithdraw("w0", "mallory")}},
		{"two withdraws", DecisionWithdrawn, knownCloser("withdrawn", "asker", "w1", "w2"),
			[]DecisionFoldEvent{foldRequest("r"), foldWithdraw("w2", "asker"), foldWithdraw("w1", "asker")}},
		{"a forged withdraw closes nothing", DecisionOpen, nil, []DecisionFoldEvent{foldRequest("r"), foldWithdraw("w", "mallory")}},
		{"malformed", DecisionInvalid, unknownCloser("malformed"), []DecisionFoldEvent{malformedRequest(model.ErrInvalidInput)}},
		{"unsupported", DecisionInvalid, unknownCloser("unsupported"), []DecisionFoldEvent{malformedRequest(model.ErrDecisionUnsupported)}},
		{"redacted", DecisionInvalid, unknownCloser("redacted"), []DecisionFoldEvent{redacted}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 2 {
				got, c := closedByOf(tc.events)
				require.Equal(t, tc.state, c.State)
				require.Equal(t, tc.want, got)
				slices.Reverse(tc.events) // the order of arrival changes nothing
			}
		})
	}
}

func TestDecisionClosedBy_Supersession(t *testing.T) {
	r, first, second := keyedRequest(), foldReplacement("s1", "u1"), foldReplacement("s2", "u2")
	got, _ := closedByOf([]DecisionFoldEvent{r, second, first})
	require.Equal(t, knownCloser("superseded", "asker", "s1", "s2"), got)

	// The delete of a replacement's ticket says nothing about this card's closer.
	other := DecisionDelete{EventID: "d", Author: "admin", UID: "u1", NodeID: "P-u1"}
	got, _ = closedByOf([]DecisionFoldEvent{r, first, second}, other)
	require.Equal(t, knownCloser("superseded", "asker", "s2"), got)
	got, c := closedByOf([]DecisionFoldEvent{r, first}, other)
	require.Equal(t, DecisionOpen, c.State, "an invalid replacement replaces nothing")
	require.Nil(t, got)

	// A cycle closes nobody.
	r.Payload.Supersedes = []string{"s1"}
	got, c = closedByOf([]DecisionFoldEvent{r, first})
	require.True(t, c.KeyConflict)
	require.Nil(t, got)

	// superseded_by can be filled on an applied card; the outcome closed it.
	r.Payload.Supersedes = nil
	got, c = closedByOf([]DecisionFoldEvent{r, first, foldAnswer("a", "yes"), foldOutcome("o", "applied", "a")})
	require.Equal(t, []string{"s1"}, c.SupersededBy)
	require.Equal(t, knownCloser("applied", "asker", "o"), got)

	// A request of another author replaces nothing.
	first.Author = "mallory"
	got, _ = closedByOf([]DecisionFoldEvent{r, first})
	require.Nil(t, got)
}

func TestDecisionClosedBy_TicketDeleted(t *testing.T) {
	path, moved := "T-1", "T-2"
	events := []DecisionFoldEvent{foldRequest("r"), foldAnswer("a", "yes"), foldOutcome("o", "applied", "a")}
	byPath := DecisionDelete{EventID: "p", Author: "paul", NodeID: "T-1"}
	for _, tc := range []struct {
		name    string
		want    *DecisionClosedBy
		deletes []DecisionDelete
	}{
		{"the delete wins over an applied outcome", knownCloser("ticket_deleted", "admin", "d"), []DecisionDelete{uidDelete("d", "admin")}},
		{"one event read twice", knownCloser("ticket_deleted", "admin", "d"), []DecisionDelete{uidDelete("d", "admin"), uidDelete("d", "admin")}},
		{"two deletes, one author", knownCloser("ticket_deleted", "admin", "d1", "d2"), []DecisionDelete{uidDelete("d2", "admin"), uidDelete("d1", "admin")}},
		{"two authors", unknownCloser("ticket_deleted", "d1", "d2"), []DecisionDelete{uidDelete("d1", "admin"), uidDelete("d2", "bob")}},
		{"no author", unknownCloser("ticket_deleted", "d"), []DecisionDelete{uidDelete("d", "")}},
		{"a missing beside a known author", unknownCloser("ticket_deleted", "d1", "d2"), []DecisionDelete{uidDelete("d1", "admin"), uidDelete("d2", "")}},
		{"no event id", unknownCloser("ticket_deleted"), []DecisionDelete{uidDelete("", "admin")}},
		{"a uid match beats a path match of another author", knownCloser("ticket_deleted", "admin", "d"), []DecisionDelete{byPath, uidDelete("d", "admin")}},
		{"path only", knownCloser("ticket_deleted", "paul", "p"), []DecisionDelete{byPath}},
		{"the stored path counts, not the renamed envelope", knownCloser("ticket_deleted", "ann", "q"), []DecisionDelete{
			{EventID: "q", Author: "ann", NodeID: "T-9", Path: &path}, {EventID: "z", Author: "zoe", NodeID: "T-1", Path: &moved}}},
		{"an unrelated delete is not named", knownCloser("ticket_deleted", "admin", "d"), []DecisionDelete{
			uidDelete("d", "admin"), {EventID: "e", Author: "eve", UID: "else", NodeID: "T-8"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 2 {
				got, c := closedByOf(events, tc.deletes...)
				require.Equal(t, "ticket_deleted", c.InvalidReason)
				require.Equal(t, tc.want, got)
				slices.Reverse(tc.deletes)
			}
		})
	}

	blocked := foldRequest("r")
	blocked.Payload.Ticket.PathMatch = []bool{false}
	got, c := closedByOf([]DecisionFoldEvent{blocked}, byPath)
	require.Equal(t, DecisionOpen, c.State, "path_match false")
	require.Nil(t, got)

	// A request that cannot be read is invalid before any delete is looked at.
	got, _ = closedByOf([]DecisionFoldEvent{malformedRequest(model.ErrInvalidInput)}, uidDelete("d", "admin"))
	require.Equal(t, unknownCloser("malformed"), got)
}

func TestDecisionClosedBy_AncestorNeedsCascade(t *testing.T) {
	r := foldRequest("r")
	r.Payload.Ticket = model.DecisionTicket{UID: "uid", Ancestors: []string{"parent"}, Paths: []string{"T-1.1", "T-1"}, PathMatch: []bool{true, true}}
	d := DecisionDelete{EventID: "d", Author: "admin", UID: "parent", NodeID: "T-1"}
	got, _ := closedByOf([]DecisionFoldEvent{r}, d)
	require.Nil(t, got)
	d.Cascade = true
	got, _ = closedByOf([]DecisionFoldEvent{r}, d)
	require.Equal(t, knownCloser("ticket_deleted", "admin", "d"), got)
	// A uid match on an ancestor beats a path match on the ticket itself.
	got, _ = closedByOf([]DecisionFoldEvent{r}, DecisionDelete{EventID: "p", Author: "paul", NodeID: "T-1.1"}, d)
	require.Equal(t, knownCloser("ticket_deleted", "admin", "d"), got)
}

// The author and the id of a delete are display facts; the fold never reads them.
func TestDecisionClosedBy_FoldIgnoresDeleteProvenance(t *testing.T) {
	events := []DecisionFoldEvent{foldRequest("r"), foldAnswer("a", "yes")}
	with := FoldDecisions(events, []DecisionDelete{uidDelete("d", "admin")})
	without := FoldDecisions(events, []DecisionDelete{{UID: "uid", NodeID: "T-1"}})
	require.Equal(t, without, with)
}

func TestDecisionClosedBy_JSONShape(t *testing.T) {
	for want, c := range map[string]*DecisionClosedBy{
		`null`: nil,
		`{"how":"ticket_deleted","status":"known","author":"admin","event_ids":["d"]}`: knownCloser("ticket_deleted", "admin", "d"),
		`{"how":"malformed","status":"unknown","author":null,"event_ids":[]}`:          unknownCloser("malformed"),
	} {
		raw, err := json.Marshal(c)
		require.NoError(t, err)
		require.JSONEq(t, want, string(raw))
	}
}

// deleteEvents returns the ids of the journal's delete events, sorted.
func deleteEvents(t *testing.T, st *sqlite.Store) []string {
	t.Helper()
	rows, err := st.WriteDB().QueryContext(context.Background(), `SELECT event_id FROM sync_events WHERE op_type='delete' ORDER BY event_id`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	ids := []string{}
	for rows.Next() {
		var id string
		require.NoError(t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(t, rows.Err())
	return ids
}

// On a real store: show and list carry the same closer, read from the journal.
func TestDecisionClosedBy_RealStore_ShowAndList(t *testing.T) {
	ctx := context.Background()
	r := newDecisionReplica(t, "closed-by")
	r.node(t, "MTIX-1")
	r.node(t, "MTIX-2")
	id, kept := r.raise(t, "MTIX-1", "k1"), r.raise(t, "MTIX-2", "k2")
	require.NoError(t, r.st.DeleteNode(ctx, "MTIX-1", false, "admin"))
	ids := deleteEvents(t, r.st)
	require.Len(t, ids, 1)
	want := knownCloser("ticket_deleted", "admin", ids...)

	v, err := r.svc.Show(ctx, id, "")
	require.NoError(t, err)
	require.Equal(t, want, v.ClosedBy)
	v, err = r.svc.Show(ctx, kept, "")
	require.NoError(t, err)
	require.Nil(t, v.ClosedBy)

	page, err := r.svc.List(ctx, "", DecisionFilter{})
	require.NoError(t, err)
	seen := map[string]*DecisionClosedBy{}
	for i := range page.Views {
		seen[page.Views[i].ID] = page.Views[i].ClosedBy
	}
	require.Equal(t, map[string]*DecisionClosedBy{id: want, kept: nil}, seen)
}

// MTIX-219.23: a matching delete without an id makes the closer unknown even
// when the other delete names the same author, whichever comes first.
func TestDecisionClosedBy_DeleteWithoutIDBesideValidOne(t *testing.T) {
	for name, ids := range map[string][]string{"missing first": {"", "d"}, "missing last": {"d", ""}} {
		got := newDecisionClosedBy("ticket_deleted", ids, []string{"admin", "admin"})
		require.Equal(t, unknownCloser("ticket_deleted", "d"), got, name)
	}
}
