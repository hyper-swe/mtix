// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
)

func withdrawEvent(t *testing.T, st *fakeDecisionStore, id string) string {
	t.Helper()
	return seedEvent(t, st, "agent-a", "founder", model.DecisionPayload{DecisionHeader: model.DecisionHeader{V: 1, Kind: "withdraw", RequestKey: "w" + id[len(id)-3:]}, Target: id, DecisionWithdraw: &model.DecisionWithdraw{ReasonCode: "moot"}})
}

func flagsFor(t *testing.T, svc *DecisionService, id, viewer string) *DecisionFlags {
	t.Helper()
	v, err := svc.Show(context.Background(), id, viewer)
	require.NoError(t, err)
	return v.Flags
}

func TestDecisionViewNoViewerOmitsFlags(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	require.Nil(t, flagsFor(t, svc, id, ""))
	require.NotNil(t, flagsFor(t, svc, id, "founder"))
}

func TestDecisionFlagClosedWithoutYourAnswer(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	wd := withdrawEvent(t, st, id)
	base := testNow.Add(-time.Hour)
	st.baseline = &base
	st.firstSeen = map[string]time.Time{wd: testNow}
	require.True(t, flagsFor(t, svc, id, "founder").ClosedWithoutYourAnswer)
	require.False(t, flagsFor(t, svc, id, "stranger").ClosedWithoutYourAnswer, "only the addressee or a listed answerer")
	st.firstSeen[wd] = base.Add(-time.Minute)
	require.False(t, flagsFor(t, svc, id, "founder").ClosedWithoutYourAnswer, "closure before the baseline is history")
	st.firstSeen[wd] = testNow
	st.baseline = nil
	require.False(t, flagsFor(t, svc, id, "founder").ClosedWithoutYourAnswer, "no flag while the baseline is unset")
	st.baseline = &base
	require.NoError(t, svc.AckClosed(context.Background(), id, "founder"))
	require.False(t, flagsFor(t, svc, id, "founder").ClosedWithoutYourAnswer, "acknowledged")
}

func TestDecisionFlagClosedByApplyNeedsOthersAnswer(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, func(r *model.DecisionRequest) { r.Answerers = []string{"b"} })
	mine := seedAnswer(t, st, "founder", id, "approve", "")
	st.local = map[string]string{mine: "founder"}
	out := seedEvent(t, st, "agent-a", "founder", model.DecisionPayload{DecisionHeader: model.DecisionHeader{V: 1, Kind: "outcome", RequestKey: "o"}, Target: id, DecisionOutcome: &model.DecisionOutcome{Answer: mine, Result: "applied"}})
	base := testNow.Add(-time.Hour)
	st.baseline = &base
	st.firstSeen = map[string]time.Time{out: testNow}
	require.False(t, flagsFor(t, svc, id, "founder").ClosedWithoutYourAnswer, "pinned answer is yours")
	require.True(t, flagsFor(t, svc, id, "b").ClosedWithoutYourAnswer, "pinned answer is not b's")
}

func TestDecisionFlagElsewhereAndAfterWithdraw(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	wd := withdrawEvent(t, st, id)
	late := seedAnswer(t, st, "founder", id, "approve", "")
	_ = wd
	f := flagsFor(t, svc, id, "founder")
	require.True(t, f.AnsweredAsYouElsewhere, "answer under your id with no local write")
	require.False(t, f.AnswerAfterWithdraw, "an unconfirmed answer is not yours (ADR-008 section 5.5)")
	st.local = map[string]string{late: "someone-else"}
	require.False(t, flagsFor(t, svc, id, "founder").AnswerAfterWithdraw, "written here under another id")
	st.local = map[string]string{late: "founder"}
	f = flagsFor(t, svc, id, "founder")
	require.False(t, f.AnsweredAsYouElsewhere)
	require.True(t, f.AnswerAfterWithdraw, "your confirmed answer came after the withdraw")

	seedAnswer(t, st, "founder", id, "approve", "unconfirmed")
	f = flagsFor(t, svc, id, "founder")
	require.True(t, f.AnsweredAsYouElsewhere)
	require.True(t, f.AnswerAfterWithdraw, "an unconfirmed answer beside it changes nothing")
}

// A confirmed answer from before the withdraw is not late, and an unconfirmed
// late answer beside it does not make it late.
func TestDecisionFlagAfterWithdraw_ConfirmedEarlyAnswer(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	early := seedAnswer(t, st, "founder", id, "approve", "early")
	withdrawEvent(t, st, id)
	seedAnswer(t, st, "founder", id, "approve", "late")
	st.local = map[string]string{early: "founder"}
	f := flagsFor(t, svc, id, "founder")
	require.True(t, f.AnsweredAsYouElsewhere)
	require.False(t, f.AnswerAfterWithdraw)
}

func TestDecisionFlagNeedsUserAndAwaitingStale(t *testing.T) {
	st := &fakeDecisionStore{}
	maxRefusals, days := 0, 0
	svc, err := NewDecisionService(st, DecisionConfig{Now: func() time.Time { return testNow },
		MaxRefusals: func() int { return maxRefusals }, AwaitingOutcomeDays: func() int { return days }})
	require.NoError(t, err)
	id := seed(t, st, nil)
	a := seedAnswer(t, st, "founder", id, "approve", "")
	st.firstSeen = map[string]time.Time{a: testNow.Add(-4 * 24 * time.Hour)}
	require.True(t, flagsFor(t, svc, id, "founder").AwaitingOutcomeStale, "default 3 days")
	st.firstSeen[a] = testNow.Add(-2 * 24 * time.Hour)
	require.False(t, flagsFor(t, svc, id, "founder").AwaitingOutcomeStale)
	days = 1
	require.True(t, flagsFor(t, svc, id, "founder").AwaitingOutcomeStale, "configured days")
	seedEvent(t, st, "agent-a", "founder", model.DecisionPayload{DecisionHeader: model.DecisionHeader{V: 1, Kind: "outcome", RequestKey: "r"}, Target: id,
		DecisionOutcome: &model.DecisionOutcome{Answer: a, SeenAnswers: []string{a}, Result: "refused", Refusal: &model.DecisionRefusal{Text: "no"}}})
	require.False(t, flagsFor(t, svc, id, "founder").NeedsUser, "unset max_refusals")
	maxRefusals = 1
	require.True(t, flagsFor(t, svc, id, "founder").NeedsUser)
}

func TestDecisionFlagSetAsideReturnsOnNewEventAndPassThrough(t *testing.T) {
	svc, st := newTestDecisionService(t)
	ctx := context.Background()
	id := seed(t, st, nil)
	require.NoError(t, svc.SetAside(ctx, id, "founder"))
	require.True(t, flagsFor(t, svc, id, "founder").SetAside)
	late := seedAnswer(t, st, "founder", id, "approve", "")
	st.firstSeen = map[string]time.Time{late: testNow.Add(time.Minute)}
	require.False(t, flagsFor(t, svc, id, "founder").SetAside, "a newer event brings the card back")
	st.rebuilding, st.ticketMissing = true, true
	f := flagsFor(t, svc, id, "founder")
	require.True(t, f.Rebuilding)
	require.True(t, f.TicketMissing)
}

func TestDecisionAnswerViews(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, func(r *model.DecisionRequest) { r.Answerers = []string{"b"} })
	a1 := seedAnswer(t, st, "founder", id, "approve", "")
	a2 := seedAnswer(t, st, "b", id, "amend", "n")
	v, err := svc.Show(context.Background(), id, "")
	require.NoError(t, err)
	require.Len(t, v.Answers, 2)
	got := map[string]DecisionAnswerView{}
	for _, a := range v.Answers {
		got[a.ID] = a
	}
	require.Equal(t, "conflicting", got[a1].Status)
	require.Equal(t, "conflicting", got[a2].Status)
	require.Equal(t, "amend", got[a2].Option)
	require.Equal(t, "n", got[a2].Note)
	require.Equal(t, "b", got[a2].Author)
	require.Equal(t, "user", got[a2].Decider.Kind)
	require.Equal(t, "cli-tty", got[a2].Channel)
	require.NotNil(t, got[a2].At)
	require.Equal(t, time.UnixMilli(defaultMS).UTC(), got[a2].At.UTC())
	require.NotNil(t, v.RaisedAt)
}

func TestDecisionListOrderAndCursor(t *testing.T) {
	svc, st := newTestDecisionService(t)
	ctx := context.Background()
	st.ms = defaultMS + 2000
	a := seed(t, st, nil)
	st.ms = defaultMS
	b := seed(t, st, nil)
	st.ms = defaultMS + 1000
	c := seed(t, st, nil)
	st.override = "legacy-plain-id"
	d := seed(t, st, nil)
	ids := func(p DecisionPage) (out []string) {
		for _, v := range p.Views {
			out = append(out, v.ID)
		}
		return out
	}
	all, err := svc.List(ctx, "founder", DecisionFilter{})
	require.NoError(t, err)
	require.Equal(t, []string{a, c, b, d}, ids(all), "raised_at desc, unknown last")
	require.Empty(t, all.Next)
	p1, err := svc.List(ctx, "founder", DecisionFilter{Limit: 2})
	require.NoError(t, err)
	require.Equal(t, []string{a, c}, ids(p1))
	require.NotEmpty(t, p1.Next)
	p2, err := svc.List(ctx, "founder", DecisionFilter{Limit: 2, Cursor: p1.Next})
	require.NoError(t, err)
	require.Equal(t, []string{b, d}, ids(p2))
	require.Empty(t, p2.Next)
	_, err = svc.List(ctx, "founder", DecisionFilter{Limit: 2, Cursor: p1.Next, Addressee: "founder"})
	wantCode(t, err, DecisionInvalidInput)
	_, err = svc.List(ctx, "other", DecisionFilter{Limit: 2, Cursor: p1.Next})
	wantCode(t, err, DecisionInvalidInput)
	_, err = svc.List(ctx, "founder", DecisionFilter{Cursor: "garbage"})
	wantCode(t, err, DecisionInvalidInput)
	since, err := svc.List(ctx, "founder", DecisionFilter{Since: time.UnixMilli(defaultMS + 500)})
	require.NoError(t, err)
	require.Equal(t, []string{a, c}, ids(since), "unknown raised_at is excluded from since filters")
	seedAnswer(t, st, "founder", b, "approve", "")
	open, err := svc.List(ctx, "founder", DecisionFilter{State: "open"})
	require.NoError(t, err)
	require.Equal(t, []string{a, c, d}, ids(open))
}

func TestBulkClosed_BaselineAndConfirmation_RecheckClosure(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	viewer := st.events[0].To
	wd := withdrawEvent(t, st, id)
	base := testNow.Add(-time.Hour)
	st.baseline = &base
	st.firstSeen = map[string]time.Time{wd: base}
	v, err := svc.Show(t.Context(), id, viewer)
	require.NoError(t, err)
	require.False(t, v.ClosedBefore(testNow))
	st.firstSeen[wd] = base.Add(time.Minute)
	v, err = svc.Show(t.Context(), id, viewer)
	require.NoError(t, err)
	require.True(t, v.ClosedBefore(testNow))
	st.firstSeen[wd] = testNow
	require.Error(t, svc.AckClosedBefore(t.Context(), v, viewer, testNow))
	require.True(t, flagsFor(t, svc, id, viewer).ClosedWithoutYourAnswer)
}

func TestClosingSeen_UsesFirstLocalArrivalAndResolvesAnswerEcho(t *testing.T) {
	r, a := foldRequest("r"), foldAnswer("a", "yes")
	echo := a
	echo.ID = "aa"
	w := foldEvent("w", "asker", "withdraw")
	w.Payload.DecisionWithdraw = &model.DecisionWithdraw{ReasonCode: "answered_elsewhere"}
	earlier := w
	earlier.ID = "z"
	base := testNow.Add(-time.Hour)
	for _, events := range [][]DecisionFoldEvent{{r, w, earlier}, {r, a, echo, foldOutcome("z", "applied", "aa")}} {
		l := loaded{req: &r, card: card(events...), rec: DecisionRecord{ID: r.ID, Events: events, FirstSeen: map[string]time.Time{"w": testNow, "z": base}, BaselineAt: &base}}
		at, ok := l.closingSeen()
		require.True(t, ok)
		require.Equal(t, base, at)
		require.False(t, l.closedWithoutYou(r.To))
	}
}
