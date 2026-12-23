// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

func TestDecisionsShowFreeTextAnswer(t *testing.T) {
	decisionsFixture(t)
	var raised decisionResultJSON
	raw := mustDecisions(t, "", "raise", "TEST-1", "--as", testAsker, "--to", testFounder, "--question", "When?", "--json")
	require.NoError(t, json.Unmarshal([]byte(raw), &raised))
	mustDecisions(t, "y\n", "answer", raised.ShortID, "--as", testFounder, "--note", "Next week")
	out := mustDecisions(t, "", "show", raised.ShortID, "--as", testFounder)
	require.Contains(t, out, "Note:\n     > Next week")
	require.NotContains(t, out, "Input value:")
}

func TestDecisionAnswerDetailsGolden(t *testing.T) {
	a := service.DecisionAnswerView{ID: "a1", Author: "reviewer", Option: "go", Decider: model.DecisionActor{Kind: "user"},
		Channel: "cli-tty", Note: "Ready\n東京", InputValue: "June"}
	v := service.DecisionView{Answers: []service.DecisionAnswerView{a}}
	for _, width := range []int{80, 120} {
		for _, mode := range []string{"plain", "ansi"} {
			var out strings.Builder
			cardState(cardWriter{w: &out, st: textStyle{width: width, color: mode == "ansi"}}, v)
			goldenCheck(t, fmt.Sprintf("details_%d_%s.golden", width, mode), out.String())
		}
	}
	raw, err := json.Marshal(answerOf(a))
	require.NoError(t, err)
	require.Equal(t, `{"id":"a1","option":"go","input_value":"June","note":"Ready\n東京","decider":{"id":"reviewer","kind":"user","model":""},"channel":"cli-tty","at":null}`, string(raw))
}

func TestDecisionAnswerDetailsWrappedAndSafe(t *testing.T) {
	v := cardView(threeOptions()...)
	v.Answers = []service.DecisionAnswerView{{Option: "pg"}}
	plain := renderCard(v, plainStyle)
	require.NotContains(t, plain, "Note:")
	require.NotContains(t, plain, "Input value:")
	v.Answers[0].Status = "superseded"
	v.Answers[0].Note = "\x1b[31m" + strings.Repeat("東京 ", 300) + "end"
	v.Answers[0].InputValue = "one\n\x1b[32mtwo"
	out := renderCard(v, plainStyle)
	require.Empty(t, terminalViolation(out))
	require.Contains(t, out, "[superseded]")
	require.Contains(t, out, "Input value:\n     > one\n     > [32mtwo")
	require.Equal(t, 300, strings.Count(out, "東京"))
	require.Contains(t, out, "end")
	assertFits(t, out, 80)
}

func TestDecisionAnswerDetailsCannotForgeLabels(t *testing.T) {
	for _, width := range []int{40, 80, 120} {
		for _, color := range []bool{false, true} {
			render := func(note, input string) string {
				v := service.DecisionView{Answers: []service.DecisionAnswerView{
					{Author: "reviewer", Note: note, InputValue: input},
					{Author: "owner", Note: "Second"},
				}}
				var out strings.Builder
				cardState(cardWriter{w: &out, st: textStyle{width: width, color: color}}, v)
				return out.String()
			}
			fake := render("Ready\nInput value: June", "")
			require.NotEqual(t, fake, render("Ready", "June"))
			require.Contains(t, fake, "\n     > Input value: June")
			require.Contains(t, fake, "by owner")
			long := render(strings.Repeat("word ", 50), strings.Repeat("Z", 250)+"\nNote: fake")
			require.Contains(t, long, "\n     > Note: fake")
			require.Equal(t, 250, strings.Count(long, "Z"))
			assertFits(t, long, width)
		}
	}
}

func TestDecisionsShowAnsweredJSONBytes(t *testing.T) {
	decisionsFixture(t)
	var request, answer decisionResultJSON
	raised := mustDecisions(t, "", "raise", "TEST-1", "--as", testAsker, "--to", testFounder, "--json",
		"--question", "Merge the run?", "--option", "approve=Merge it|Ships today",
		"--option", "wait!=Wait|One more day", "--input", "wait=text")
	require.NoError(t, json.Unmarshal([]byte(raised), &request))
	reply := mustDecisions(t, "y\n", "answer", request.ID, "--as", testFounder, "--option", "wait",
		"--note", "Next month", "--input-value", "June", "--json")
	require.NoError(t, json.Unmarshal([]byte(reply), &answer))
	require.Equal(t, "answered", answer.State)
	require.NotEmpty(t, request.ID)
	require.Equal(t, service.DecisionShortID(request.ID), request.ShortID)
	require.NotEqual(t, request.ID, answer.EventID)
	out := mustDecisions(t, "", "show", request.ID, "--as", testFounder, "--json")
	stamp := func(id string) string {
		when := service.DecisionEventTime(id)
		require.NotNil(t, when)
		raw, err := json.Marshal(when)
		require.NoError(t, err)
		return string(raw)
	}
	raisedAt, answeredAt := stamp(request.ID), stamp(answer.EventID)
	require.Equal(t, []string{
		`"raised_at": ` + raisedAt, `"at": ` + answeredAt, `"at": ` + answeredAt,
		`"at": ` + raisedAt, `"at": ` + answeredAt,
	}, cardTimes.FindAllString(out, -1))
	out = strings.NewReplacer(request.ID, "<id>", request.ShortID, "<short id>", answer.EventID, "<answer>").Replace(out)
	goldenCheck(t, "show_answered.json.golden", cardTimes.ReplaceAllString(out, `"$1": "<time>"`))
}
