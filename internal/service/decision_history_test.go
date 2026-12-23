// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// at moves the fake's clock to n seconds after its default time.
func (f *fakeDecisionStore) at(n int64) { f.ms = defaultMS + n*1000 }

func historyTime(n int64) time.Time { return time.UnixMilli(defaultMS + n*1000).UTC() }

func noOutcome(r *model.DecisionRequest) { r.RequiresOutcome = false }

func seedApplied(t *testing.T, st *fakeDecisionStore, id, answer string) string {
	t.Helper()
	return seedEvent(t, st, "agent-a", "founder", model.DecisionPayload{
		DecisionHeader: model.DecisionHeader{V: 1, Kind: "outcome", RequestKey: fmt.Sprintf("o-%d", st.seq)},
		Target:         id, DecisionOutcome: &model.DecisionOutcome{Answer: answer, Result: "applied"}})
}

func history(t *testing.T, svc *DecisionService, f DecisionFilter) DecisionPage {
	t.Helper()
	f.History = true
	page, err := svc.List(context.Background(), "", f)
	require.NoError(t, err)
	return page
}

func viewIDs(p DecisionPage) []string {
	ids := []string{}
	for _, v := range p.Views {
		ids = append(ids, v.ID)
	}
	return ids
}

func TestDecisionHistory_EachClosedState_HasTheTimeOfItsClosingEvent(t *testing.T) {
	svc, st := newTestDecisionService(t)
	st.at(1)
	applied := seed(t, st, nil)
	withdrawn := seed(t, st, nil)
	answered := seed(t, st, noOutcome)
	waiting := seed(t, st, nil)
	open := seed(t, st, nil)
	old := seed(t, st, nil)
	st.at(10)
	answer := seedAnswer(t, st, "founder", applied, "approve", "one")
	st.at(20)
	seedApplied(t, st, applied, answer)
	st.at(30)
	withdrawEvent(t, st, withdrawn)
	st.at(40)
	seedAnswer(t, st, "founder", answered, "approve", "two")
	seedAnswer(t, st, "founder", waiting, "approve", "three")
	st.at(50)
	next := seed(t, st, func(r *model.DecisionRequest) { r.Supersedes = []string{old} })

	page := history(t, svc, DecisionFilter{})
	require.Equal(t, []string{old, answered, withdrawn, applied}, viewIDs(page), "closing time, newest first")
	for i, want := range []int64{50, 40, 30, 20} {
		require.NotNil(t, page.Views[i].ClosedAt)
		require.Equal(t, historyTime(want), *page.Views[i].ClosedAt)
	}
	require.Equal(t, 1, page.AwaitingOutcome, "an answered card that waits is counted, not listed")
	require.NotContains(t, viewIDs(page), open)
	require.NotContains(t, viewIDs(page), next)
	require.Empty(t, page.Next)
}

func TestDecisionHistory_TicketDeleted_UsesTheTimeOfTheDelete(t *testing.T) {
	svc, st := newTestDecisionService(t)
	seed(t, st, nil)
	st.at(7)
	st.deleted, st.deleteID, st.deleteRow = true, st.nextID(), 1
	page := history(t, svc, DecisionFilter{})
	require.Len(t, page.Views, 1)
	require.Equal(t, DecisionInvalid, page.Views[0].Card.State)
	require.Equal(t, historyTime(7), *page.Views[0].ClosedAt)

	st.deleteRow = 99
	require.Empty(t, history(t, svc, DecisionFilter{}).Views, "a delete past the position has not happened yet")
}

func TestDecisionHistory_UnknownTime_IsLastAndCountedUnderADateFilter(t *testing.T) {
	svc, st := newTestDecisionService(t)
	unknown := seed(t, st, nil)
	known := seed(t, st, nil)
	st.override = "00000000-0000-4000-8000-000000000001"
	withdrawEvent(t, st, unknown)
	st.at(5)
	withdrawEvent(t, st, known)

	page := history(t, svc, DecisionFilter{})
	require.Equal(t, []string{known, unknown}, viewIDs(page))
	require.Nil(t, page.Views[1].ClosedAt)
	require.Zero(t, page.UnknownTimeLeftOut)

	for name, f := range map[string]DecisionFilter{"since": {Since: historyTime(5)}, "until": {Until: historyTime(5)}} {
		page = history(t, svc, f)
		require.Equal(t, []string{known}, viewIDs(page), name+" is inclusive")
		require.Equal(t, 1, page.UnknownTimeLeftOut, name)
	}
	require.Empty(t, history(t, svc, DecisionFilter{Since: historyTime(6)}).Views)
	require.Empty(t, history(t, svc, DecisionFilter{Until: historyTime(4)}).Views)
}

func TestDecisionHistory_OtherFirstSeenTimes_GiveTheSameOrder(t *testing.T) {
	svc, st := newTestDecisionService(t)
	a, b := seed(t, st, nil), seed(t, st, nil)
	st.at(1)
	wa := withdrawEvent(t, st, a)
	st.at(2)
	wb := withdrawEvent(t, st, b)
	st.firstSeen = map[string]time.Time{wa: testNow, wb: testNow.Add(time.Hour)}
	here := viewIDs(history(t, svc, DecisionFilter{}))
	st.firstSeen = map[string]time.Time{wa: testNow.Add(time.Hour), wb: testNow}
	require.Equal(t, here, viewIDs(history(t, svc, DecisionFilter{})), "a later clone shows the same order")
	require.Equal(t, []string{b, a}, here)
}

// TestDecisionHistory_ChangesBetweenPages covers the two ways paging by closing
// time alone goes wrong: a card that closes again later jumps over the cursor
// and is lost, and one that gets an earlier time falls behind it and repeats.
func TestDecisionHistory_ChangesBetweenPages_NoneLostNoneTwice(t *testing.T) {
	svc, st := newTestDecisionService(t)
	ids := make([]string, 4)
	for i := range ids {
		ids[i] = seed(t, st, noOutcome)
	}
	stillOpen := seed(t, st, nil)
	for i, id := range ids {
		st.at(int64(10 * (i + 1)))
		seedAnswer(t, st, "founder", id, "approve", fmt.Sprint(i))
	}
	first := history(t, svc, DecisionFilter{Limit: 2})
	require.Equal(t, []string{ids[3], ids[2]}, viewIDs(first))
	require.NotEmpty(t, first.Next)

	st.at(100)
	withdrawEvent(t, st, ids[1]) // not shown yet, closes again later than page one
	withdrawEvent(t, st, stillOpen)
	st.at(5)
	withdrawEvent(t, st, ids[3]) // shown already, a late sync with an earlier time

	second := history(t, svc, DecisionFilter{Limit: 2, Cursor: first.Next})
	require.Equal(t, []string{ids[1], ids[0]}, viewIDs(second))
	require.Equal(t, DecisionWithdrawn, second.Views[0].Card.State, "the card is shown as it is now")
	require.Equal(t, historyTime(20), *second.Views[0].ClosedAt, "its place is that of the first page")
	require.Empty(t, second.Next)
	require.Contains(t, viewIDs(history(t, svc, DecisionFilter{})), stillOpen, "a reload shows the new one")
}

// TestDecisionHistory_SmallPages_LoadOnlyTheirCards pins the cost: the first
// page reads each decision once, a later one only the cards it shows.
func TestDecisionHistory_SmallPages_LoadOnlyTheirCards(t *testing.T) {
	const total, limit = 300, 2
	svc, st := newTestDecisionService(t)
	for i := range total {
		st.at(int64(i))
		withdrawEvent(t, st, seed(t, st, nil))
	}
	first := history(t, svc, DecisionFilter{Limit: limit})
	require.LessOrEqual(t, st.loads.Load(), int64(total+limit), "each decision once, then the cards of the page")

	next, seen := first.Next, viewIDs(first)
	for range 3 {
		st.loads.Store(0)
		st.lists.Store(0)
		page := history(t, svc, DecisionFilter{Limit: limit, Cursor: next})
		require.Len(t, page.Views, limit)
		require.EqualValues(t, limit, st.loads.Load())
		require.Zero(t, st.lists.Load())
		next, seen = page.Next, append(seen, viewIDs(page)...)
	}
	require.Equal(t, viewIDs(history(t, svc, DecisionFilter{Limit: len(seen)})), seen)
}

// TestDecisionHistory_SnapshotGone_SamePage pins that a kept first page only
// saves work: another process, or one that dropped it, gives the same page.
func TestDecisionHistory_SnapshotGone_SamePage(t *testing.T) {
	svc, st := newTestDecisionService(t)
	for i := range 6 {
		st.at(int64(i))
		withdrawEvent(t, st, seed(t, st, nil))
	}
	waiting := seed(t, st, nil)
	seedAnswer(t, st, "founder", waiting, "approve", "")
	first := history(t, svc, DecisionFilter{Limit: 2})
	withdrawEvent(t, st, waiting)
	kept := history(t, svc, DecisionFilter{Limit: 2, Cursor: first.Next})
	require.Equal(t, 1, kept.AwaitingOutcome, "the counts are those of the first page")

	restarted, err := NewDecisionService(st, svc.cfg)
	require.NoError(t, err)
	fresh := history(t, restarted, DecisionFilter{Limit: 2, Cursor: first.Next})
	require.Equal(t, viewIDs(kept), viewIDs(fresh))
	require.Equal(t, kept.Next, fresh.Next)
	require.Equal(t, kept.AwaitingOutcome, fresh.AwaitingOutcome)
}

// erase takes the text of the events away, as a rewrite of the journal does.
func erase(st *fakeDecisionStore, ids ...string) {
	for i := range st.events {
		if slices.Contains(ids, st.events[i].ID) {
			st.events[i].Redacted = true
		}
	}
	st.rewrites++
}

// TestDecisionHistory_ErasedBetweenPages_KeptEqualsRestarted pins that the
// counts and the cursor of a later page tell as little about an erased text as
// its rows do: the same page as from a process that kept nothing.
func TestDecisionHistory_ErasedBetweenPages_KeptEqualsRestarted(t *testing.T) {
	type board struct{ closed, waitingAnswer, undated string }
	for name, tc := range map[string]struct {
		filter           DecisionFilter
		erased           func(b board) string
		waiting, unknown int
		more             bool
	}{
		"waiting answer":    {filter: DecisionFilter{}, erased: func(b board) string { return b.waitingAnswer }, more: true},
		"undated card":      {filter: DecisionFilter{Since: historyTime(-1)}, erased: func(b board) string { return b.undated }, waiting: 1, more: true},
		"card of next page": {filter: DecisionFilter{Since: historyTime(-1)}, erased: func(b board) string { return b.closed }, waiting: 1, unknown: 1},
	} {
		t.Run(name, func(t *testing.T) {
			svc, st := newTestDecisionService(t)
			secret := func(r *model.DecisionRequest) { r.Question = "secretword?" }
			ids := make([]string, 3)
			for i := range ids {
				ids[i] = seed(t, st, secret)
				st.at(int64(10 - i))
				withdrawEvent(t, st, ids[i])
			}
			undated := seed(t, st, secret)
			st.override = "00000000-0000-4000-8000-000000000001"
			withdrawEvent(t, st, undated)
			answer := seedAnswer(t, st, "founder", seed(t, st, nil), "approve", "secretword")

			tc.filter.Query, tc.filter.Limit = "secretword", 1
			first := history(t, svc, tc.filter)
			require.Equal(t, ids[:1], viewIDs(first))
			require.Equal(t, 1, first.AwaitingOutcome)

			erase(st, tc.erased(board{closed: ids[2], waitingAnswer: answer, undated: undated}))
			tc.filter.Cursor = first.Next
			kept := history(t, svc, tc.filter)
			restarted, err := NewDecisionService(st, svc.cfg)
			require.NoError(t, err)
			fresh := history(t, restarted, tc.filter)

			require.Equal(t, ids[1:2], viewIDs(kept))
			require.Equal(t, viewIDs(fresh), viewIDs(kept))
			require.Equal(t, tc.waiting, kept.AwaitingOutcome)
			require.Equal(t, fresh.AwaitingOutcome, kept.AwaitingOutcome)
			require.Equal(t, tc.unknown, kept.UnknownTimeLeftOut)
			require.Equal(t, fresh.UnknownTimeLeftOut, kept.UnknownTimeLeftOut)
			require.Equal(t, tc.more, kept.Next != "", "an erased card is not announced as a next page")
			require.Equal(t, fresh.Next, kept.Next)
		})
	}
}

// TestDecisionHistory_StaleIndex_KeepsNothing pins that no page is kept while
// the index waits for a rebuild: a second rewrite would leave no trace then.
func TestDecisionHistory_StaleIndex_KeepsNothing(t *testing.T) {
	svc, st := newTestDecisionService(t)
	for i := range 3 {
		st.at(int64(i))
		withdrawEvent(t, st, seed(t, st, nil))
	}
	st.indexStale = true
	first := history(t, svc, DecisionFilter{Limit: 1})
	require.Empty(t, svc.history.held)
	st.lists.Store(0)
	history(t, svc, DecisionFilter{Limit: 1, Cursor: first.Next})
	require.EqualValues(t, 1, st.lists.Load(), "the board is read again")
}

// TestDecisionHistory_ErasedAfterTheFirstPage_IsNoHit pins that a kept page
// does not show a match whose text was erased, also when the erasure lands
// between the check of the kept page and the read of the card.
func TestDecisionHistory_ErasedAfterTheFirstPage_IsNoHit(t *testing.T) {
	svc, st := newTestDecisionService(t)
	ids := make([]string, 3)
	for i := range ids {
		ids[i] = seed(t, st, func(r *model.DecisionRequest) { r.Question = "secretword?" })
		st.at(int64(10 - i))
		withdrawEvent(t, st, ids[i])
	}
	first := history(t, svc, DecisionFilter{Query: "secretword", Limit: 1})
	require.Equal(t, ids[:1], viewIDs(first))
	for i := range st.events {
		if st.events[i].ID == ids[1] {
			st.events[i].Redacted = true
		}
	}
	second := history(t, svc, DecisionFilter{Query: "secretword", Limit: 1, Cursor: first.Next})
	require.Equal(t, ids[2:], viewIDs(second))
}

func TestHistorySnapshots_AreFewAndShortLived(t *testing.T) {
	var held historySnapshots
	at := DecisionPosition{Row: 1, EventID: "e"}
	for i := range maxHistorySnapshots + 1 {
		held.keep(historySnapshot{tag: fmt.Sprint(i), at: at, stamp: "s", made: testNow})
	}
	require.Len(t, held.held, maxHistorySnapshots)
	_, ok := held.find("0", at, "s", testNow)
	require.False(t, ok, "the oldest goes first")
	_, ok = held.find("1", DecisionPosition{Row: 2, EventID: "e"}, "s", testNow)
	require.False(t, ok, "another position is another list")
	_, ok = held.find("1", at, "t", testNow)
	require.False(t, ok, "a text was replaced since")
	_, ok = held.find("1", at, "s", testNow.Add(historySnapshotAge))
	require.True(t, ok)
	held.keep(historySnapshot{tag: "1", at: at, stamp: "s", made: testNow, unknown: 5})
	require.Len(t, held.held, maxHistorySnapshots, "the same pages are kept once")
	_, ok = held.find("1", at, "s", testNow.Add(historySnapshotAge+1))
	require.False(t, ok)
	require.Empty(t, held.held, "old ones do not stay in memory")
}

// TestDecisionHistory_BoundsInsideAMillisecond pins that a date with a finer
// fraction than the closing time is not rounded to it.
func TestDecisionHistory_BoundsInsideAMillisecond(t *testing.T) {
	svc, st := newTestDecisionService(t)
	for range 2 {
		id := seed(t, st, nil)
		st.at(5)
		withdrawEvent(t, st, id)
	}
	closed := historyTime(5)
	for _, tc := range []struct {
		name string
		f    DecisionFilter
		want int
	}{
		{"since just after", DecisionFilter{Since: closed.Add(500 * time.Microsecond)}, 0},
		{"since equal", DecisionFilter{Since: closed}, 2},
		{"until just before", DecisionFilter{Until: closed.Add(-time.Microsecond)}, 0},
		{"until just after", DecisionFilter{Until: closed.Add(500 * time.Microsecond)}, 2},
	} {
		require.Len(t, history(t, svc, tc.f).Views, tc.want, tc.name)
	}
	first := history(t, svc, DecisionFilter{Until: closed, Limit: 1})
	require.NotEmpty(t, first.Next)
	_, err := svc.List(context.Background(), "", DecisionFilter{History: true, Limit: 1, Cursor: first.Next, Until: closed.Add(time.Microsecond)})
	wantCode(t, err, DecisionInvalidInput)
}

func TestDecisionHistory_CursorOfAnotherListOrJournal_IsRefused(t *testing.T) {
	svc, st := newTestDecisionService(t)
	for range 3 {
		withdrawEvent(t, st, seed(t, st, nil))
	}
	ctx := context.Background()
	hist := history(t, svc, DecisionFilter{Limit: 1}).Next
	plain, err := svc.List(ctx, "", DecisionFilter{Limit: 1})
	require.NoError(t, err)
	for name, f := range map[string]DecisionFilter{
		"other query":            {History: true, Limit: 1, Cursor: hist, Query: "x"},
		"other project":          {History: true, Limit: 1, Cursor: hist, Project: "T"},
		"other until":            {History: true, Limit: 1, Cursor: hist, Until: testNow},
		"plain cursor":           {History: true, Limit: 1, Cursor: plain.Next},
		"history cursor on list": {Limit: 1, Cursor: hist},
		"not a cursor":           {History: true, Cursor: "%%"},
	} {
		_, err := svc.List(ctx, "", f)
		require.Error(t, err, name)
		wantCode(t, err, DecisionInvalidInput)
	}
	st.rewritten = true
	_, err = svc.List(ctx, "", DecisionFilter{History: true, Limit: 1, Cursor: hist})
	wantCode(t, err, DecisionInvalidInput)
}

// TestDecisionHistory_TwoSessions_EachKeepsItsOwnPages pins that two sessions
// on one service never use each other's kept pages: a cursor goes on only for
// the viewer that got it, and the flags are always those of the reader.
func TestDecisionHistory_TwoSessions_EachKeepsItsOwnPages(t *testing.T) {
	svc, st := newTestDecisionService(t)
	answerers := []string{"founder", "reviewer", "founder", "reviewer"}
	ids := make([]string, len(answerers))
	for i, author := range answerers {
		st.at(int64(10 * i))
		ids[i] = seed(t, st, func(r *model.DecisionRequest) {
			noOutcome(r)
			r.Answerers = []string{"reviewer"}
		})
		seedAnswer(t, st, author, ids[i], "approve", fmt.Sprint(i))
	}
	ctx := context.Background()
	bind := func(id string) *DecisionSession {
		sess, err := svc.BindSession(id, "web")
		require.NoError(t, err)
		return sess
	}
	// No answer was written here, so each one is "answered as you elsewhere"
	// for its author and for nobody else.
	read := func(sess *DecisionSession, cursor string, want ...int) string {
		page, err := svc.ListAs(ctx, sess, DecisionFilter{History: true, Limit: 2, Cursor: cursor})
		require.NoError(t, err)
		require.Len(t, page.Views, len(want))
		for i, n := range want {
			v := page.Views[i]
			require.Equal(t, ids[n], v.ID)
			require.NotNil(t, v.Flags)
			require.Equal(t, answerers[n] == sess.ID(), v.Flags.AnsweredAsYouElsewhere, "card %d for %s", n, sess.ID())
		}
		return page.Next
	}
	founder, reviewer := bind("founder"), bind("reviewer")
	founderNext := read(founder, "", 3, 2)
	reviewerNext := read(reviewer, "", 3, 2)
	require.NotEmpty(t, founderNext)
	require.NotEqual(t, founderNext, reviewerNext)

	for name, c := range map[string]struct {
		sess   *DecisionSession
		cursor string
	}{
		"reviewer with the founder's cursor": {reviewer, founderNext},
		"founder with the reviewer's cursor": {founder, reviewerNext},
		"no session":                         {nil, founderNext},
	} {
		page, err := svc.ListAs(ctx, c.sess, DecisionFilter{History: true, Limit: 2, Cursor: c.cursor})
		require.Error(t, err, name)
		wantCode(t, err, DecisionInvalidInput)
		require.Empty(t, page.Views, name)
	}

	st.lists.Store(0)
	require.Empty(t, read(founder, founderNext, 1, 0))
	require.Empty(t, read(reviewer, reviewerNext, 1, 0))
	require.Zero(t, st.lists.Load(), "both went on from their own kept pages")
	read(reviewer, "", 3, 2)
}

func TestDecisionHistory_Query_IsPlainTextInQuestionAnswerAndNote(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, func(r *model.DecisionRequest) {
		noOutcome(r)
		r.Question = `Ship 100% of the_plan "now"?`
		r.Options[0].Label = "Go ahead"
	})
	seedAnswer(t, st, "founder", id, "approve", "After Lunch")
	other := seed(t, st, noOutcome)
	seedAnswer(t, st, "founder", other, "directive", "")
	for q, want := range map[string][]string{
		"100%": {id}, "the_plan": {id}, `"now"`: {id}, "SHIP": {id}, "after lunch": {id}, "go AHEAD": {id},
		"do it": {other}, "%": {id}, "_": {id}, "thexplan": {}, "agent-a": {}, "' OR 1=1 --": {},
	} {
		require.Equal(t, want, viewIDs(history(t, svc, DecisionFilter{Query: q})), q)
	}
}

func TestDecisionHistory_Query_NeverHitsErasedText(t *testing.T) {
	svc, st := newTestDecisionService(t)
	erased := seed(t, st, func(r *model.DecisionRequest) { r.Question = "secretword?" })
	card := seed(t, st, noOutcome)
	note := seedAnswer(t, st, "founder", card, "approve", "secretword")
	seedAnswer(t, st, "founder", card, "approve", "secretword")
	require.Equal(t, []string{card}, viewIDs(history(t, svc, DecisionFilter{Query: "secretword"})), "readable text is found")
	for i := range st.events {
		if e := &st.events[i]; e.ID == erased || e.ID >= note {
			e.Redacted = true
		}
	}
	page := history(t, svc, DecisionFilter{Query: "secretword"})
	require.Empty(t, page.Views)
	require.Zero(t, page.AwaitingOutcome+page.UnknownTimeLeftOut, "a count tells as much as a hit")
	require.Contains(t, viewIDs(history(t, svc, DecisionFilter{})), erased, "the row itself stays")
}

func TestDecisionHistory_ProjectStateAndKey(t *testing.T) {
	svc, st := newTestDecisionService(t)
	st.nodeID = "MY-APP-1.2"
	keyed := seed(t, st, func(r *model.DecisionRequest) { r.Key = "k" })
	withdrawEvent(t, st, keyed)
	answered := seed(t, st, noOutcome)
	st.at(1)
	seedAnswer(t, st, "founder", answered, "approve", "")
	require.Len(t, history(t, svc, DecisionFilter{Project: "MY-APP"}).Views, 2)
	for _, p := range []string{"MY", "MY-AP", "MY-APP-1", "my-app", "MY-APPX"} {
		require.Empty(t, history(t, svc, DecisionFilter{Project: p}).Views, p)
	}
	require.Equal(t, []string{keyed}, viewIDs(history(t, svc, DecisionFilter{Key: "k"})))
	require.Equal(t, []string{answered}, viewIDs(history(t, svc, DecisionFilter{State: "answered"})))
	require.Equal(t, []string{keyed}, viewIDs(history(t, svc, DecisionFilter{State: "withdrawn"})))
}

// TestDecisionHistory_SQLite runs the paging rule and the delete time over the
// real journal, whose row numbers the cursor relies on.
func TestDecisionHistory_SQLite_PagesAndTicketDelete(t *testing.T) {
	svc, st := realDecisionService(t, DecisionConfig{})
	ctx := context.Background()
	require.Empty(t, history(t, svc, DecisionFilter{}).Views, "a board without decisions")
	no := false
	ids := make([]string, 3)
	for i := range ids {
		key := fmt.Sprintf("h%d", i)
		res, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: key, Request: baseRequest(), RequiresOutcome: &no})
		require.NoError(t, err)
		ids[i] = res.EventID
		_, err = svc.Answer(ctx, AnswerRequest{Ref: ids[i], Author: "founder", RequestKey: "a" + key, Answer: okAnswer("approve")})
		require.NoError(t, err)
	}
	first := history(t, svc, DecisionFilter{Limit: 1, Project: "MTIX"})
	require.Len(t, first.Views, 1)
	hidden := ""
	for _, id := range ids {
		if id != first.Views[0].ID {
			hidden = id
		}
	}
	_, err := svc.Withdraw(ctx, WithdrawRequest{Ref: hidden, Author: "agent-a", RequestKey: "w", Withdraw: model.DecisionWithdraw{ReasonCode: "moot"}})
	require.NoError(t, err)
	seen := viewIDs(first)
	for next := first.Next; next != ""; {
		page := history(t, svc, DecisionFilter{Limit: 1, Project: "MTIX", Cursor: next})
		seen, next = append(seen, viewIDs(page)...), page.Next
		require.LessOrEqual(t, len(seen), len(ids), strings.Join(seen, " "))
	}
	require.ElementsMatch(t, ids, seen)

	raised := raiseReal(t, svc, "gone", "Still needed?")
	require.NoError(t, st.DeleteNode(ctx, "MTIX-1", false, "founder"))
	for _, v := range history(t, svc, DecisionFilter{}).Views {
		if v.ID == raised.EventID {
			require.Equal(t, DecisionInvalid, v.Card.State)
			require.NotNil(t, v.ClosedAt, "the delete event has a time")
			return
		}
	}
	t.Fatal("the decision of a deleted ticket is missing from history")
}
