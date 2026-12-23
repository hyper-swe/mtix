// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// MTIX-219.76: an own answer on a card with options.
func ownAnswerValue(note string) model.DecisionAnswer {
	a := okAnswer("")
	a.InputValue, a.Note = "", note
	return a
}

func ownAns(svc *DecisionService, ref, key string, a model.DecisionAnswer) (DecisionResult, error) {
	return svc.Answer(context.Background(), AnswerRequest{Ref: ref, Author: "founder", RequestKey: key, Answer: a, OwnAnswer: true})
}

func TestFoldDecisions_OwnAnswer(t *testing.T) {
	request := foldRequest("r")
	request.Payload.Options = []model.DecisionOption{{ID: "change", Label: "change"}}

	own := foldAnswer("a", "change, but only after the audit")
	got := card(request, own)
	assert.EqualValues(t, "answered", got.State)
	assert.Equal(t, "a", got.EffectiveAnswer)

	// An own answer never agrees with an option answer, whatever its note says.
	pick := foldAnswer("b", "change, but only after the audit")
	pick.Author, pick.Payload.Option = "delegate", "change"
	got = card(request, own, pick)
	assert.EqualValues(t, "conflicted", got.State)
	assert.ElementsMatch(t, []string{"a", "b"}, got.ConflictingAnswers)
}

func TestDecisionSQLiteOwnAnswer(t *testing.T) {
	svc, _ := realDecisionService(t, DecisionConfig{})
	raised := raiseReal(t, svc, "k1", "Merge it?")

	res, err := ownAns(svc, raised.EventID, "a1", ownAnswerValue("Neither: wait for the audit."))
	require.NoError(t, err)
	require.Equal(t, DecisionAnswered, res.State)
	view, err := svc.Show(context.Background(), raised.EventID, "founder")
	require.NoError(t, err)
	require.Len(t, view.Answers, 1)

	again, err := ownAns(svc, raised.EventID, "a2", ownAnswerValue("  Neither: wait for the audit.  "))
	require.NoError(t, err)
	assert.True(t, again.Idempotent, "the same words are the same answer")

	_, err = ownAns(svc, raised.EventID, "a3", ownAnswerValue("Go."))
	wantCode(t, err, DecisionConflict)
	_, err = ans(svc, raised.EventID, "founder", "a4", okAnswer("approve"))
	wantCode(t, err, DecisionConflict)
}

func TestDecisionSQLiteOwnAnswerRefusals(t *testing.T) {
	svc, _ := realDecisionService(t, DecisionConfig{})
	raised := raiseReal(t, svc, "k1", "Merge it?")

	_, err := ownAns(svc, raised.EventID, "a1", ownAnswerValue("  "))
	wantCode(t, err, DecisionNoteRequired)

	unopened := ownAnswerValue("wait")
	unopened.OpenedLinks = nil
	_, err = ownAns(svc, raised.EventID, "a2", unopened)
	wantCode(t, err, DecisionLinkNotOpened)

	agent := ownAnswerValue("wait")
	agent.Decider.Kind, agent.Channel = "agent", "mcp"
	_, err = ownAns(svc, raised.EventID, "a3", agent)
	require.Error(t, err, "a user-only card refuses an agent in its own words too")
}

// Input rules (F6a): a lost option field never becomes an answer.
func TestDecisionSQLiteOwnAnswerInputRules(t *testing.T) {
	svc, _ := realDecisionService(t, DecisionConfig{})
	raised := raiseReal(t, svc, "k1", "Merge it?")

	_, err := ans(svc, raised.EventID, "founder", "a1", ownAnswerValue("wait"))
	wantCode(t, err, DecisionInvalidInput)

	_, err = ownAns(svc, raised.EventID, "a2", okAnswer("approve"))
	wantCode(t, err, DecisionInvalidInput)

	withInput := ownAnswerValue("wait")
	withInput.InputValue = "v"
	_, err = ownAns(svc, raised.EventID, "a3", withInput)
	wantCode(t, err, DecisionInvalidInput)

	req := baseRequest()
	req.Question, req.Options = "Why?", nil
	free, err := svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "k2", Request: req})
	require.NoError(t, err)
	_, err = ownAns(svc, free.EventID, "a4", ownAnswerValue("because"))
	wantCode(t, err, DecisionInvalidInput)
}

// F3 and F4: the asker's line says who answered and through which channel,
// never the note; readers get answer_form.
func TestDecisionOwnAnswerMailLineAndForm(t *testing.T) {
	svc, st := newTestDecisionService(t)
	raised, err := svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: "k1", Request: baseRequest()})
	require.NoError(t, err)

	_, err = ownAns(svc, raised.EventID, "a1", ownAnswerValue("secret words"))
	require.NoError(t, err)

	built, err := st.writes[len(st.writes)-1].Build(DecisionBuild{})
	require.NoError(t, err)
	body := built.Body
	assert.Contains(t, body, "own answer, none of the listed options")
	assert.Contains(t, body, "decider founder (user, declared)")
	assert.Contains(t, body, "channel cli-tty")
	assert.NotContains(t, body, "secret words")

	view, err := svc.Show(context.Background(), raised.EventID, "founder")
	require.NoError(t, err)
	require.Len(t, view.Answers, 1)
	assert.Equal(t, "own", view.Answers[0].Form)
}

// F2: an outcome applied that carries a receipt must not name an own answer.
func TestDecisionSQLiteOwnAnswerReceiptRefused(t *testing.T) {
	svc, _ := realDecisionService(t, DecisionConfig{})
	raised := raiseReal(t, svc, "k1", "Merge it?")
	res, err := ownAns(svc, raised.EventID, "a1", ownAnswerValue("wait"))
	require.NoError(t, err)

	out := OutcomeRequest{Ref: raised.EventID, Author: "agent-a", RequestKey: "o1", Answer: res.EventID, Result: "applied",
		Receipt: &model.DecisionReceipt{Ledger: "l"}}
	_, err = svc.Outcome(context.Background(), out)
	wantCode(t, err, DecisionInvalidInput)

	out.Receipt = nil
	_, err = svc.Outcome(context.Background(), out)
	require.NoError(t, err)
}

// ADR-008 3.4: own answer against own answer.
func TestFoldDecisions_OwnAgainstOwn(t *testing.T) {
	request := foldRequest("r")
	request.Payload.Options = []model.DecisionOption{{ID: "change", Label: "change"}}
	first, same := foldAnswer("a", "wait"), foldAnswer("b", "wait")
	same.Author = "delegate"

	got := card(request, first, same)
	assert.EqualValues(t, "answered", got.State)
	assert.ElementsMatch(t, []string{"a", "b"}, got.AgreeingAnswers)

	other := foldAnswer("b", "go")
	other.Author = "delegate"
	assert.EqualValues(t, "conflicted", card(request, first, other).State)
}

// The option and free_text forms, and the free-text mail words.
func TestDecisionAnswerFormAndMailWords(t *testing.T) {
	for name, tc := range map[string]struct {
		options    bool
		option     string
		form, line string
	}{
		"option":    {true, "approve", "option", ": option approve;"},
		"free text": {false, "", "free_text", ": free text;"},
	} {
		t.Run(name, func(t *testing.T) {
			svc, st := newTestDecisionService(t)
			req := baseRequest()
			if !tc.options {
				req.Options = nil
			}
			raised, err := svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: "k1", Request: req})
			require.NoError(t, err)

			_, err = ans(svc, raised.EventID, "founder", "a1", okAnswer(tc.option))
			require.NoError(t, err)

			built, err := st.writes[len(st.writes)-1].Build(DecisionBuild{})
			require.NoError(t, err)
			assert.Contains(t, built.Body, tc.line)
			view, err := svc.Show(context.Background(), raised.EventID, "founder")
			require.NoError(t, err)
			require.Len(t, view.Answers, 1)
			assert.Equal(t, tc.form, view.Answers[0].Form)
		})
	}
}
