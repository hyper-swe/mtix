// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
)

func sessAnswer(ref, key, option string) SessionAnswer {
	return SessionAnswer{Ref: ref, RequestKey: key, Option: option, Note: "ok", OpenedLinks: []int{0}}
}

func TestBindSession_InvalidInput_IsRefused(t *testing.T) {
	svc, _ := newTestDecisionService(t)
	tests := []struct {
		name, id, channel string
		code              DecisionCode
	}{
		{"empty id", "", "web", DecisionIdentityRequired},
		{"cli is not an identity", "cli", "web", DecisionIdentityRequired},
		{"empty channel", "founder", "", DecisionInvalidInput},
		{"cli-tty is not a session channel", "founder", "cli-tty", DecisionInvalidInput},
		{"anonymous front end", "founder", "frontend:", DecisionInvalidInput},
		{"unknown channel", "founder", "mcp", DecisionInvalidInput},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sess, err := svc.BindSession(tt.id, tt.channel)
			wantCode(t, err, tt.code)
			require.Nil(t, sess)
		})
	}
	sess, err := svc.BindSession("founder", "web")
	require.NoError(t, err)
	require.Equal(t, "founder", sess.ID())
	require.Equal(t, "web", sess.Channel())
	var none *DecisionSession
	require.Empty(t, none.ID())
	require.Empty(t, none.Channel())
}

// The author of a session answer is the bound id; the request type has no
// author field, so the identity mtix serve runs under cannot reach the write.
func TestAnswerAs_BoundSession_WritesAsBoundID(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	sess, err := svc.BindSession("founder", "web")
	require.NoError(t, err)
	res, err := svc.AnswerAs(context.Background(), sess, sessAnswer(id, "k1", "approve"))
	require.NoError(t, err)
	require.Equal(t, DecisionAnswered, res.State)
	require.Len(t, st.writes, 1)
	require.Equal(t, "founder", st.writes[0].Author)
	last := st.events[len(st.events)-1]
	require.Equal(t, "founder", last.Author)
	require.Equal(t, "web", last.Payload.Channel)
	require.Equal(t, "user", last.Payload.Decider.Kind)
	require.Nil(t, last.Payload.Attestation, "a web answer carries no attestation")
}

func TestAnswerAs_ListedAnswererOwnsWriteAndInboxAck(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, func(r *model.DecisionRequest) { r.Answerers = []string{"user-1"} })
	require.NotEqual(t, "user-1", st.events[0].To)
	sess, err := svc.BindSession("user-1", "web")
	require.NoError(t, err)
	res, err := svc.AnswerAs(t.Context(), sess, sessAnswer(id, "listed", "approve"))
	require.NoError(t, err)
	require.Equal(t, DecisionAnswered, res.State)
	require.Len(t, st.writes, 1)
	write := st.writes[0]
	require.Equal(t, "user-1", write.Author)
	require.Equal(t, "user-1", st.events[len(st.events)-1].Author)
	// Only the answerer's own inbox can be acknowledged, never the addressee's.
	require.Equal(t, "user-1", write.AckAgent)
	require.Equal(t, id, write.AckEvent)
}

// A session bound to the serve identity is not the addressee, so a card
// addressed to the human cannot be answered through it.
func TestAnswerAs_ServeIdentityIsNotAnAnswerer_WritesNothing(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	serve, err := svc.BindSession("serve-os-user", "web")
	require.NoError(t, err)
	_, err = svc.AnswerAs(context.Background(), serve, sessAnswer(id, "k1", "approve"))
	wantCode(t, err, DecisionNotAnAnswerer)
	require.Empty(t, st.writes)
}

func TestAnswerAs_NoSession_IsRefusedBeforeAnyWrite(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	_, err := svc.AnswerAs(context.Background(), nil, sessAnswer(id, "k1", "approve"))
	wantCode(t, err, DecisionIdentityRequired)
	require.Empty(t, st.writes)
}

func TestAnswerAs_AsAsker_IsRefusedAsSelfAnswer(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	sess, err := svc.BindSession("agent-a", "web")
	require.NoError(t, err)
	_, err = svc.AnswerAs(context.Background(), sess, sessAnswer(id, "k1", "approve"))
	wantCode(t, err, DecisionSelfAnswer)
	require.Empty(t, st.writes)
}

func TestAnswerAs_FrontendChannel_NeedsAttestationAndKeepsIt(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	sess, err := svc.BindSession("founder", "frontend:hyperswe")
	require.NoError(t, err)
	_, err = svc.AnswerAs(context.Background(), sess, sessAnswer(id, "k1", "approve"))
	wantCode(t, err, DecisionAttestation)
	require.Empty(t, st.writes)
	a := sessAnswer(id, "k2", "approve")
	a.Attestation = &model.DecisionAttestation{Frontend: "hyperswe", User: "founder", ClickedAt: testNow.Format(time.RFC3339)}
	_, err = svc.AnswerAs(context.Background(), sess, a)
	require.NoError(t, err)
	got := st.events[len(st.events)-1].Payload.DecisionAnswer
	require.Equal(t, "frontend:hyperswe", got.Channel)
	require.NotNil(t, got.Attestation)
}

func TestShowAs_ViewerIsBoundID_NoSessionOmitsFlags(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	late := seedAnswer(t, st, "founder", id, "approve", "")
	_ = late
	ctx := context.Background()
	v, err := svc.ShowAs(ctx, nil, id)
	require.NoError(t, err)
	require.Nil(t, v.Flags, "no session: no per-viewer flags")
	sess, err := svc.BindSession("founder", "web")
	require.NoError(t, err)
	v, err = svc.ShowAs(ctx, sess, id)
	require.NoError(t, err)
	require.NotNil(t, v.Flags)
	require.True(t, v.Flags.AnsweredAsYouElsewhere, "an answer under the bound id with no local write")
	other, err := svc.BindSession("someone-else", "web")
	require.NoError(t, err)
	v, err = svc.ShowAs(ctx, other, id)
	require.NoError(t, err)
	require.False(t, v.Flags.AnsweredAsYouElsewhere, "the flag follows the bound id only")
	_, err = svc.ShowAs(ctx, sess, "d-00000000")
	wantCode(t, err, DecisionNotFound)
}

func TestListAs_ViewerIsBoundID_NoSessionOmitsFlags(t *testing.T) {
	svc, st := newTestDecisionService(t)
	seed(t, st, nil)
	ctx := context.Background()
	page, err := svc.ListAs(ctx, nil, DecisionFilter{Addressee: "founder"})
	require.NoError(t, err)
	require.Len(t, page.Views, 1)
	require.Nil(t, page.Views[0].Flags)
	sess, err := svc.BindSession("founder", "web")
	require.NoError(t, err)
	page, err = svc.ListAs(ctx, sess, DecisionFilter{Addressee: "founder"})
	require.NoError(t, err)
	require.NotNil(t, page.Views[0].Flags)
}

func TestSessionAcks_RecordedUnderBoundID(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, func(r *model.DecisionRequest) { r.Answerers = []string{"b"} })
	// Bound to the listed answerer, not the addressee, so a hard-coded viewer
	// cannot pass.
	sess, err := svc.BindSession("b", "web")
	require.NoError(t, err)
	ctx := context.Background()
	require.NoError(t, svc.SetAsideAs(ctx, sess, id))
	require.Len(t, st.acks, 1)
	require.Equal(t, fakeAck{id: id, by: "b", kind: "set_aside", at: testNow}, st.acks[0])
	wd := withdrawEvent(t, st, id)
	_ = wd
	require.NoError(t, svc.AckClosedAs(ctx, sess, id))
	require.Equal(t, "b", st.acks[1].by)
	require.Equal(t, "closed", st.acks[1].kind)
	for _, call := range []func(context.Context, *DecisionSession, string) error{svc.AckClosedAs, svc.AckAttentionAs, svc.SetAsideAs} {
		wantCode(t, call(ctx, nil, id), DecisionIdentityRequired)
	}
	require.Len(t, st.acks, 2, "a refused session writes no ack")
	require.Error(t, svc.AckAttentionAs(ctx, sess, id), "the card does not need attention")
}

// Hostile (ADR-008 section 5.5): a forged answer under the viewer's own id,
// then a forged applied outcome that names it, still flags the card for the
// bound viewer, and the forged answer is shown as answered elsewhere.
func TestSessionFlags_ForgedAnswerAndForgedOutcome_StillFlagged(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	forged := seedAnswer(t, st, "founder", id, "approve", "") // synced in, never written here
	out := seedEvent(t, st, "agent-a", "founder", model.DecisionPayload{
		DecisionHeader: model.DecisionHeader{V: 1, Kind: "outcome", RequestKey: "o"},
		Target:         id, DecisionOutcome: &model.DecisionOutcome{Answer: forged, Result: "applied"}})
	base := testNow.Add(-time.Hour)
	st.baseline = &base
	st.firstSeen = map[string]time.Time{forged: testNow, out: testNow}
	sess, err := svc.BindSession("founder", "web")
	require.NoError(t, err)
	v, err := svc.ShowAs(context.Background(), sess, id)
	require.NoError(t, err)
	require.Equal(t, DecisionApplied, v.Card.State)
	require.True(t, v.Flags.ClosedWithoutYourAnswer, "the forged answer was not written on this replica")
	require.True(t, v.Flags.AnsweredAsYouElsewhere)
	st.local = map[string]string{forged: "founder"}
	v, err = svc.ShowAs(context.Background(), sess, id)
	require.NoError(t, err)
	require.False(t, v.Flags.ClosedWithoutYourAnswer, "control: a genuine local write is yours")
}

// On the real journal a session answer is a local write under the bound id, so
// it counts as yours and is never labelled as answered elsewhere.
func TestAnswerAs_RealJournal_IsAYourLocalWrite(t *testing.T) {
	svc, _ := realDecisionService(t, DecisionConfig{})
	ctx := context.Background()
	id := raiseReal(t, svc, "k1", "Merge it?").EventID
	sess, err := svc.BindSession("founder", "web")
	require.NoError(t, err)
	a := sessAnswer(id, "a1", "approve")
	res, err := svc.AnswerAs(ctx, sess, a)
	require.NoError(t, err)
	v, err := svc.ShowAs(ctx, sess, id)
	require.NoError(t, err)
	require.Len(t, v.Answers, 1)
	require.Equal(t, res.EventID, v.Answers[0].ID)
	require.Equal(t, "founder", v.Answers[0].Author)
	require.Equal(t, "web", v.Answers[0].Channel)
	require.False(t, v.Flags.AnsweredAsYouElsewhere)
	again, err := svc.AnswerAs(ctx, sess, a)
	require.NoError(t, err)
	require.True(t, again.Idempotent)
}

// A session answer has no field through which a caller could name an author,
// a decider or a channel: the identity mtix serve runs under can only reach
// the write by being the bound id itself (ADR-008 section 9.2).
func TestSessionAnswer_HasNoIdentityFields(t *testing.T) {
	typ := reflect.TypeOf(SessionAnswer{})
	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Name
		require.NotContains(t, []string{"Author", "Decider", "Channel", "AnswerAs", "ID"}, name,
			"SessionAnswer must not carry an identity field")
	}
}

// The web channel carries no attestation: one supplied by the caller is dropped,
// never written as if a front end had attested the click.
func TestAnswerAs_WebChannel_DropsSuppliedAttestation(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	sess, err := svc.BindSession("founder", "web")
	require.NoError(t, err)
	a := sessAnswer(id, "k1", "approve")
	a.Attestation = &model.DecisionAttestation{Frontend: "hyperswe", User: "founder", ClickedAt: testNow.Format(time.RFC3339)}
	_, err = svc.AnswerAs(context.Background(), sess, a)
	require.NoError(t, err)
	got := st.events[len(st.events)-1].Payload.DecisionAnswer
	require.Equal(t, "web", got.Channel)
	require.Nil(t, got.Attestation, "a web answer never carries an attestation")
}

func TestListAs_AddresseeDoesNotChooseViewer(t *testing.T) {
	ctx := context.Background()
	svc, st := newTestDecisionService(t)
	id := seed(t, st, func(r *model.DecisionRequest) { r.Answerers = []string{"reader"} })
	require.NoError(t, svc.SetAside(ctx, id, "reader"))
	filter := DecisionFilter{Addressee: "founder"}
	for _, viewer := range []string{"reader", "founder"} {
		sess, err := svc.BindSession(viewer, "web")
		require.NoError(t, err)
		page, err := svc.ListAs(ctx, sess, filter)
		require.NoError(t, err)
		require.Len(t, page.Views, 1)
		require.Equal(t, id, page.Views[0].ID)
		require.NotNil(t, page.Views[0].Flags)
		require.Equal(t, viewer == "reader", page.Views[0].Flags.SetAside, viewer)
	}
}

func TestAckAttentionAs_ClearsOnlyForBoundViewer(t *testing.T) {
	svc, st := newTestDecisionService(t)
	id := seed(t, st, nil)
	answer := seedAnswer(t, st, "founder", id, "approve", "")
	seedEvent(t, st, "agent-a", "founder", model.DecisionPayload{
		DecisionHeader: model.DecisionHeader{V: 1, Kind: "outcome", RequestKey: "applied"},
		Target:         id, DecisionOutcome: &model.DecisionOutcome{Answer: answer, Result: "applied"}})
	withdrawEvent(t, st, id)
	sess, err := svc.BindSession("founder", "web")
	require.NoError(t, err)
	require.True(t, flagsFor(t, svc, id, sess.ID()).NeedsAttention)
	require.NoError(t, svc.AckAttentionAs(context.Background(), sess, id))
	require.Equal(t, []fakeAck{{id: id, by: "founder", kind: "attention", at: testNow}}, st.acks)
	require.False(t, flagsFor(t, svc, id, sess.ID()).NeedsAttention)
	require.True(t, flagsFor(t, svc, id, sess.Channel()).NeedsAttention)
}

func TestBindSession_FrontendName(t *testing.T) {
	svc, _ := newTestDecisionService(t)
	for _, name := range []string{"a", "2", "board.ui-1_a", strings.Repeat("a", 32)} {
		sess, err := svc.BindSession("reader", "frontend:"+name)
		require.NoError(t, err)
		require.Equal(t, "frontend:"+name, sess.Channel())
	}
	for _, name := range []string{"", ".", "-app", "_app", "App", "a b", "app\n", "a:b", "a/b", "a\\b", "é", strings.Repeat("a", 33)} {
		sess, err := svc.BindSession("reader", "frontend:"+name)
		require.Nil(t, sess, "name %q", name)
		wantCode(t, err, DecisionInvalidInput)
	}
}
