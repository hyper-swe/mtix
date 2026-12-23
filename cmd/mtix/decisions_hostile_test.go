// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/testutil"
)

// MTIX-219.9 hostile output: stored decision text (question, context, option
// label, consequence, recommendation reason, note, asker) never reaches a terminal as a control,
// escape, bidirectional or invisible character; --json keeps the exact value.

func TestDecisionsHostileText_NeverReachesTerminal(t *testing.T) {
	decisionsFixture(t)
	accepted := 0
	for _, f := range testutil.HostileText() {
		if len(f.Value) > 4096 {
			continue // a size-cap fixture, covered by the model's own bounds tests
		}
		out, _, err := runDecisions(t, "", "raise", "TEST-1", "--as", testAsker, "--to", testFounder, "--json",
			"--question", f.Value, "--context", f.Value, "--option", "a="+f.Value+"|"+f.Value, "--recommend", "a", "--reason", f.Value)
		if err != nil {
			continue // refused at write time (for example a NUL): nothing is stored
		}
		accepted++
		var res decisionResultJSON
		require.NoError(t, json.Unmarshal([]byte(out), &res), f.Name)

		useDecisionEnv(t, true, "NO_COLOR=1")
		for _, args := range [][]string{{"list", "--as", testFounder},
			{"list", "--as", testFounder, "--state", "open"}} {
			text := mustDecisions(t, "", args...)
			assert.Empty(t, terminalViolation(text), "%s: %v", f.Name, args)
		}
		for _, setting := range []string{"TERM=xterm", "NO_COLOR=1"} {
			useDecisionEnv(t, true, setting)
			text := mustDecisions(t, "", "show", res.ShortID, "--as", testFounder)
			if setting == "TERM=xterm" {
				text = stripCardColors(text)
			}
			assert.Empty(t, terminalViolation(text), "%s: %s", f.Name, setting)
		}
		// Without a terminal the card writes no code of its own, so nothing is removed before the check.
		useDecisionEnv(t, false)
		piped := mustDecisions(t, "", "show", res.ShortID, "--as", testFounder)
		assert.Contains(t, piped, "\nRECOMMENDATION\n", f.Name)
		assert.Empty(t, terminalViolation(piped), "%s: show without a terminal", f.Name)
		useDecisionEnv(t, true, "LANG=C")
		var card decisionCardJSON
		require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", "show", res.ShortID, "--json")), &card), f.Name)
		assert.NotEmpty(t, card.Question, f.Name)
	}
	require.Positive(t, accepted, "at least one hostile fixture is storable")
}

func TestDecisionsShow_StoredColorsMatchCleanCard(t *testing.T) {
	decisionsFixture(t)
	raw := ansiBold + "A" + ansiReset + ansiDim + "B" + ansiGreen + "C" + ansiYellow + "D" + ansiRed + "E" + ansiHeader + "F"
	_, short := raiseOnTicket(t, raw, "--context", raw)
	svc, err := service.NewDecisionService(service.NewSQLiteDecisionStore(app.store), service.DecisionConfig{Now: app.decisionEnv.now})
	require.NoError(t, err)
	v, err := svc.Show(context.Background(), short, "")
	require.NoError(t, err)
	require.NotNil(t, v.Request)
	require.Equal(t, raw, v.Request.Question)
	for _, state := range []string{"all", "open"} {
		args := []string{"list", "--as", testFounder}
		if state == "open" {
			args = append(args, "--state", state)
		}
		assert.Contains(t, mustDecisions(t, "", args...), truncateRunes(format.SafeLine(raw), questionWidth))
	}
	clean := v
	req := *v.Request
	req.Question = format.SafeBlock(req.Question)
	req.Context = format.SafeBlock(req.Context)
	clean.Request = &req
	require.NotEqual(t, raw, req.Question)
	for _, width := range []int{80, 120} {
		for _, color := range []bool{false, true} {
			st := textStyle{width: width, color: color}
			assert.Equal(t, renderCard(clean, st), renderCard(v, st))
		}
	}
}

func TestDecisionsHostileAnswerPrompt_NeverReachesTerminal(t *testing.T) {
	decisionsFixture(t)
	for _, f := range testutil.HostileText() {
		if len(f.Value) > 4096 {
			continue
		}
		out, _, err := runDecisions(t, "", "raise", "TEST-1", "--as", testAsker, "--to", testFounder, "--json",
			"--question", f.Value, "--option", `approve="Yes"`)
		if err != nil {
			continue
		}
		var res decisionResultJSON
		require.NoError(t, json.Unmarshal([]byte(out), &res))
		stdout, prompt, _ := runDecisions(t, "n\n", "answer", res.ShortID, "--as", testFounder, "--option", "approve", "--note", f.Value)
		assert.NotEmpty(t, prompt, "%s: the prompt is shown on stderr", f.Name)
		assert.Empty(t, terminalViolation(prompt+stdout), f.Name)
	}
}

func TestDecisionsErrorsEchoNoControlBytes(t *testing.T) {
	decisionsFixture(t)
	for _, f := range testutil.HostileIDs() {
		_, _, err := runDecisions(t, "", "answer", f.Value, "--as", testFounder, "--option", "approve")
		require.Error(t, err, f.Name)
		assert.Empty(t, terminalViolation(err.Error()), "%s: %q", f.Name, err.Error())
	}
}

// stripCardColors removes the color codes the card itself writes, so that any
// other escape byte, such as one from hostile stored text, is still reported.
func stripCardColors(text string) string {
	return strings.NewReplacer(ansiReset, "", ansiBold, "", ansiDim, "", ansiGreen, "",
		ansiYellow, "", ansiRed, "", ansiHeader, "").Replace(text)
}

// Rebuild the complete graph for each side, including option inputs,
// recommendation, links and event payloads. No expected field aliases raw.
func colorProbe() (*service.DecisionView, map[string]*string) {
	v := cardView(threeOptions()...)
	v.Answers = []service.DecisionAnswerView{{Option: "pg", Author: "one"}}
	v.Events = []service.DecisionFoldEvent{{Author: v.Asker}, {Author: v.Asker}}
	o := &model.DecisionOutcome{Refusal: &model.DecisionRefusal{}}
	w := &model.DecisionWithdraw{}
	v.Events[0].Payload.Kind = "outcome"
	v.Events[0].Payload.DecisionOutcome = o
	v.Events[1].Payload.DecisionWithdraw = w
	r, a := v.Request, &v.Answers[0]
	return &v, map[string]*string{
		"short": &v.ShortID, "ticket": &v.NodeID, "asker": &v.Asker, "kind": &r.Asker.Kind, "to": &v.To,
		"question": &r.Question, "context": &r.Context, "deadline": &r.Deadline,
		"id": &r.Options[0].ID, "label": &r.Options[1].Label, "description": &r.Options[1].Consequence,
		"input": &r.Options[1].Input.Type, "choice": &r.Recommend.Option, "reason": &r.Recommend.Reason,
		"link kind": &r.Links[0].Kind, "url": &r.Links[0].URL,
		"answer": &a.Option, "author": &a.Author, "actor": &a.Decider.Kind, "channel": &a.Channel, "event": &a.ID,
		"result": &o.Result, "outcome answer": &o.Answer, "refusal": &o.Refusal.Text,
		"withdraw code": &w.ReasonCode, "withdraw reason": &w.Reason,
	}
}

func TestShowText_EachFieldRejectsStoredStyles(t *testing.T) {
	raw := "probe" + ansiBold + ansiDim + ansiYellow + ansiHeader + ansiRed + ansiGreen + ansiReset
	_, fields := colorProbe()
	for name := range fields {
		t.Run(name, func(t *testing.T) {
			got, g := colorProbe()
			want, w := colorProbe()
			*g[name] = raw
			*w[name] = format.SafeLine(raw)
			if name == "asker" {
				for i := range got.Events {
					got.Events[i].Author = got.Asker
					want.Events[i].Author = want.Asker
				}
			}
			require.Equal(t, raw, *g[name])
			for _, width := range []int{80, 120} {
				for _, color := range []bool{false, true} {
					style := textStyle{width: width, color: color}
					expected := renderCard(*want, style)
					require.Contains(t, expected, "probe")
					assert.Equal(t, expected, renderCard(*got, style))
				}
			}
		})
	}
}
