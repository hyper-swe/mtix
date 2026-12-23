// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/hyper-swe/mtix/internal/hooks"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
	"os"
	"path/filepath"
	"testing"
)

type decisionDeliveries []hooks.Delivery

func (*decisionDeliveries) Name() string { return hooks.AdapterInbox }
func (d *decisionDeliveries) Deliver(_ context.Context, v hooks.Delivery) error {
	*d = append(*d, v)
	return nil
}

func TestDecisionDispatchOnce(t *testing.T) {
	svc, st := realDecisionService(t, DecisionConfig{})
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "hooks.yaml"), []byte(`hooks:
  - name: changed
    match:
      events: [decision.raised, decision.answered, decision.conflicted, decision.withdrawn, decision.outcome, decision.superseded]
    deliver: [inbox]
  - name: ordinary
    match:
      events: [comment.addressed]
    deliver: [inbox]
  - name: wrong
    match:
      events: [decision.raised]
      to-agent: other
    deliver: [inbox]
`), 0600))
	d := NewHooksDispatcher(st, dir, nil)
	var got decisionDeliveries
	d.registry = hooks.NewRegistry(&got)
	r := raiseReal(t, svc, "raise-1", "Sensitive question?")
	retry := raiseReal(t, svc, "raise-1", "Sensitive question?")
	require.True(t, retry.Idempotent)
	_, err := svc.Withdraw(t.Context(), WithdrawRequest{Ref: r.EventID, Author: "agent-a", RequestKey: "w1", Withdraw: model.DecisionWithdraw{ReasonCode: "no_longer_needed"}})
	require.NoError(t, err)
	d.Dispatch(t.Context())
	d.Dispatch(t.Context())
	var names []string
	for _, del := range got {
		names = append(names, del.Event.Name)
		require.NotContains(t, string(del.EventJSON), "Sensitive")
		if del.Hook.Name == "changed" {
			var body map[string]any
			require.NoError(t, json.Unmarshal(del.EventJSON, &body))
			require.Equal(t, []any{r.EventID}, body["decision_ids"])
			require.Equal(t, del.JournalEventID, body["event_id"])
			require.NotContains(t, body, "body")
		}
	}
	require.ElementsMatch(t, []string{"decision.raised", "decision.withdrawn", "comment.addressed", "comment.addressed"}, names)
}

func TestDecisionChangeNames(t *testing.T) {
	r := foldRequest("r")
	a, b := foldAnswer("a", "yes"), foldAnswer("b", "no")
	o := foldOutcome("o", "applied", "a")
	n := foldRequest("next")
	n.Payload.Supersedes = []string{"r"}
	echo := a
	echo.ID = "0"
	for _, tc := range []struct {
		events []DecisionFoldEvent
		names  []string
	}{
		{[]DecisionFoldEvent{r, a}, []string{"decision.answered"}},
		{[]DecisionFoldEvent{r, a, b}, []string{"decision.conflicted"}},
		{[]DecisionFoldEvent{r, a, b, o}, []string{"decision.outcome"}},
		{[]DecisionFoldEvent{r, n}, []string{"decision.raised", "decision.superseded"}},
		{[]DecisionFoldEvent{r, a, echo}, nil},
	} {
		var names []string
		for _, e := range decisionChanges(hooks.Event{}, tc.events, nil) {
			names = append(names, e.Name)
		}
		require.ElementsMatch(t, tc.names, names)
	}
}
func TestDecisionDispatchReplacement(t *testing.T) {
	svc, st := realDecisionService(t, DecisionConfig{})
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "hooks.yaml"), []byte(`hooks:
  - name: changes
    match:
      events: [decision.superseded, decision.raised]
    deliver: [inbox]
  - name: ordinary
    match:
      events: [comment.addressed]
    deliver: [inbox]
`), 0600))
	d := NewHooksDispatcher(st, dir, nil)
	var got decisionDeliveries
	d.registry = hooks.NewRegistry(&got)
	_, err := raiseAs(svc, "rk1", "gate", "First?")
	require.NoError(t, err)
	_, err = raiseAs(svc, "rk2", "gate", "Second?")
	require.NoError(t, err)
	d.Dispatch(t.Context())
	d.Dispatch(t.Context())
	var names []string
	for _, del := range got {
		names = append(names, del.Event.Name)
	}
	require.ElementsMatch(t, []string{"decision.raised", "decision.raised", "decision.superseded", "comment.addressed", "comment.addressed"}, names)
}
func TestDecisionLateRequestAndOldRecipient(t *testing.T) {
	r, n := foldRequest("r"), foldRequest("n")
	r.Payload.Key, n.Payload.Key = "gate", "gate"
	n.Payload.Supersedes = []string{"r"}
	n.To = "new"
	n.Payload.Ticket.Paths = []string{"T-2"}
	w := foldEvent("w", "asker", "withdraw")
	w.Payload.DecisionWithdraw = &model.DecisionWithdraw{ReasonCode: "no_longer_needed"}
	for _, tc := range []struct {
		events []DecisionFoldEvent
		name   string
	}{
		{[]DecisionFoldEvent{foldAnswer("a", "yes"), r}, "decision.answered"},
		{[]DecisionFoldEvent{w, r}, "decision.withdrawn"},
		{[]DecisionFoldEvent{n, r}, "decision.superseded"},
		{[]DecisionFoldEvent{r, n}, "decision.superseded"},
	} {
		changes := decisionChanges(hooks.Event{ToAgent: "new", NodeID: "T-2"}, tc.events, nil)
		require.Len(t, changes, 2)
		require.Equal(t, tc.name, changes[1].Name)
		if tc.name == "decision.superseded" {
			require.Equal(t, "user-a", changes[1].ToAgent)
			require.Equal(t, "T-1", changes[1].NodeID)
		}
	}
}
func TestDecisionChanges_OutOfOrder_UsesEffectiveAuthor(t *testing.T) {
	r, a := foldRequest("r"), foldAnswer("a", "yes")
	a.To = r.Author
	for _, result := range []string{"applied", "refused"} {
		o := foldOutcome("o", result, "a", "a")
		for _, seq := range [][]DecisionFoldEvent{{r, o, a}, {r, a, o}, {a, r, o}, {a, o, r}, {o, r, a}} {
			count := 0
			for i, row := range seq {
				base := hooks.Event{Author: row.Author, ToAgent: row.To}
				for _, e := range decisionChanges(base, seq[:i+1], nil) {
					switch e.Name {
					case "decision.outcome":
						count++
						require.Equal(t, o.Author, e.Author)
						require.Equal(t, o.To, e.ToAgent)
					case "decision.answered":
						require.Equal(t, a.Author, e.Author)
						require.Equal(t, a.To, e.ToAgent)
						h := hooks.Hook{Match: hooks.Match{Events: []string{"decision.answered"}, FromAgentNot: r.Author}}
						require.True(t, h.Matches(e))
					}
				}
			}
			require.Equal(t, 1, count, result)
		}
	}
}

// Each column lists ordered notices at that prefix, with the actual card
// state. R = raised, Ax = answered by x, C = conflicted, O = outcome.
func TestDecisionChanges_ReceiveOrder(t *testing.T) {
	data, err := os.ReadFile("testdata/decision-notices.txt")
	require.NoError(t, err)
	groups := strings.Split(strings.TrimSpace(string(data)), "\n\n")
	require.Len(t, groups, 8)
	for _, group := range groups {
		lines := strings.Split(group, "\n")
		require.Len(t, lines, 25)
		kind, result, _ := strings.Cut(lines[0], " ")
		rows := noticeRows(kind, result)
		seen := map[string]bool{}
		for _, line := range lines[1:] {
			cols := strings.Split(line, " | ")
			require.Len(t, cols, 5)
			order := cols[0]
			require.False(t, seen[order])
			seen[order] = true
			t.Run(lines[0]+"/"+order, func(t *testing.T) {
				require.Len(t, order, 4)
				var prefix []DecisionFoldEvent
				for i, key := range order {
					row, ok := rows[key]
					require.True(t, ok)
					require.NotContains(t, order[:i], string(key))
					prefix = append(prefix, row)
					base := hooks.Event{Author: row.Author, ToAgent: row.To}
					choices := decisionChanges(base, prefix, nil)
					want := cols[i+1]
					if want == "-" {
						require.Empty(t, choices)
						continue
					}
					codes, state, _ := strings.Cut(want, ":")
					names := strings.Split(codes, "+")
					require.Len(t, choices, len(names), want)
					for j, code := range names {
						e := choices[j]
						require.Equal(t, map[byte]string{'R': "decision.raised", 'A': "decision.answered", 'C': "decision.conflicted", 'O': "decision.outcome"}[code[0]], e.Name)
						require.Equal(t, []string{"r"}, e.DecisionIDs)
						require.Equal(t, state, e.DecisionState)
						if code != "C" {
							witness := rows[rune(strings.ToLower(code)[len(code)-1])]
							require.Equal(t, witness.Author, e.Author)
							require.Equal(t, witness.To, e.ToAgent)
						}
					}
					h := hooks.Hook{Match: hooks.Match{Events: []string{"decision.raised", "decision.answered", "decision.conflicted", "decision.outcome"}}}
					require.Equal(t, choices, selectTriggers(h, decisionChanges(base, prefix, nil)))
				}
			})
		}
	}
}

func noticeRows(kind, result string) map[rune]DecisionFoldEvent {
	r, b := foldRequest("r"), foldAnswer("b", "yes")
	b.To = r.Author
	x := foldAnswer("a", "yes")
	x.Author, x.To = "delegate", r.Author
	if strings.HasPrefix(kind, "renew-") {
		x = foldAnswer("c", "yes")
		x.To = r.Author
	} else if kind == "alias" {
		x = b
		x.ID = "a"
	}
	if strings.HasSuffix(kind, "different") {
		x.Payload.Note = "no"
	}
	o := foldOutcome("o", result, "b")
	if result == "refused" {
		o.Payload.SeenAnswers = []string{"b"}
	}
	return map[rune]DecisionFoldEvent{'r': r, 'b': b, 'o': o, rune(x.ID[0]): x}
}

func TestDecisionChanges_OutcomeEchoWithLowerID(t *testing.T) {
	o := foldOutcome("o", "applied", "b")
	echo := o
	echo.ID = "d"
	require.Empty(t, decisionChanges(hooks.Event{}, []DecisionFoldEvent{foldRequest("r"), o, echo}, nil))
	rows := []DecisionFoldEvent{foldRequest("r"), o, echo, foldAnswer("b", "yes")}
	got := decisionChanges(hooks.Event{}, rows, nil)
	require.Len(t, got, 2)
	require.Equal(t, "decision.answered", got[0].Name)
	require.Equal(t, "decision.outcome", got[1].Name)
}

func TestDecisionChanges_RequestAliasResolvesSupersession(t *testing.T) {
	for _, tc := range []struct{ first, late string }{{"a", "b"}, {"b", "a"}} {
		t.Run(tc.first+"-then-"+tc.late, func(t *testing.T) {
			original := foldRequest(tc.first)
			alias := original
			alias.ID = tc.late
			next := foldRequest("n")
			next.Payload.Supersedes = []string{alias.ID}
			rows := []DecisionFoldEvent{original, next, alias}
			changes := decisionChanges(hooks.Event{}, rows, nil)
			require.Len(t, changes, 1)
			require.Equal(t, "decision.superseded", changes[0].Name)
			require.Equal(t, []string{"a"}, changes[0].DecisionIDs)
			require.Equal(t, "superseded", changes[0].DecisionState)
			require.Equal(t, original.To, changes[0].ToAgent)
			// If the edge already resolved, even a new minimum is not a transition.
			next.Payload.Supersedes = []string{original.ID}
			require.Empty(t, decisionChanges(hooks.Event{}, []DecisionFoldEvent{original, next, alias}, nil))
		})
	}
}

func TestDecisionTriggers_PreviewAndDispatchRequireExplicitSubscription(t *testing.T) {
	// Exercise the dry-run matcher directly: the file loader rejects empty lists.
	wildcard := hooks.Hook{Name: "ordinary"}
	explicit := hooks.Hook{Name: "cards", Match: hooks.Match{Events: []string{"decision.raised"}}}
	cfg := hooks.Config{Hooks: []hooks.Hook{wildcard, explicit}}
	preview := hooks.Event{Name: "decision.raised"}
	require.Equal(t, []hooks.Hook{explicit}, cfg.MatchingHooks(preview))
	ordinary := hooks.Event{Name: hooks.EventCommentAddressed}
	require.Equal(t, []hooks.Hook{wildcard}, cfg.MatchingHooks(ordinary))
	notice := preview
	notice.DecisionIDs = []string{"a"}
	choices := []hooks.Event{ordinary, notice}
	require.Equal(t, []hooks.Event{ordinary}, selectTriggers(wildcard, choices))
	require.Equal(t, []hooks.Event{notice}, selectTriggers(explicit, choices))
}
