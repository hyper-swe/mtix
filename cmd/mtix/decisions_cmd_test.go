// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// MTIX-219.9: mtix decisions, driven through the real cobra tree, the real
// service and a real store (initTestApp). Only the terminal, environment and
// evidence sources are injected (appContext.decisionEnv).

const (
	testAsker   = "agent-a"
	testFounder = "founder"
)

var decisionTestNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// useDecisionEnv injects the process view of a test: tty and environment.
func useDecisionEnv(t *testing.T, tty bool, environ ...string) {
	t.Helper()
	session := int64(42)
	app.decisionEnv = &decisionEnv{
		promptTTY:  func(io.Writer) bool { return tty },
		isTTY:      func() bool { return tty },
		environ:    func() []string { return environ },
		ancestors:  func() []string { return []string{"bash", "tmux"} },
		ttySession: func() *int64 { return &session },
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// runDecisions runs mtix decisions <args> and returns stdout, stderr and the error.
func runDecisions(t *testing.T, stdin string, args ...string) (string, string, error) {
	t.Helper()
	root := &cobra.Command{Use: "mtix", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().BoolVar(&app.jsonOutput, "json", false, "")
	root.AddCommand(newDecisionsCmd())
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(append([]string{"decisions"}, args...))
	err := root.Execute()
	return out.String(), errOut.String(), err
}

func mustDecisions(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	out, _, err := runDecisions(t, stdin, args...)
	require.NoError(t, err, "mtix decisions %v", args)
	return out
}

func decisionsFixture(t *testing.T) {
	t.Helper()
	initTestApp(t)
	useDecisionEnv(t, true, "LANG=C")
	_, err := app.nodeSvc.CreateNode(context.Background(), &service.CreateNodeRequest{Project: "TEST", Title: "Ticket", Creator: "tester"})
	require.NoError(t, err)
}

// raiseOnTicket raises a two-option decision as the asker and returns its ids.
func raiseOnTicket(t *testing.T, question string, extra ...string) (id, short string) {
	t.Helper()
	args := append([]string{"raise", "TEST-1", "--as", testAsker, "--to", testFounder, "--question", question, "--json",
		"--option", `approve="Merge it|Ships today"`, "--option", `decline="Do not merge"`}, extra...)
	var res decisionResultJSON
	require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", args...)), &res))
	require.Equal(t, "open", res.State)
	return res.ID, res.ShortID
}

func showCard(t *testing.T, ref string) decisionCardJSON {
	t.Helper()
	var c decisionCardJSON
	require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", "show", ref, "--as", testFounder, "--json")), &c))
	return c
}

func TestDecisionsLifecycle_RaiseAnswerOutcome(t *testing.T) {
	decisionsFixture(t)
	id, short := raiseOnTicket(t, "Merge the run?")

	list := mustDecisions(t, "", "list", "--as", testFounder)
	assert.Contains(t, list, short)
	assert.Contains(t, list, "OPEN")
	assert.Contains(t, list, "TEST-1")
	assert.Contains(t, list, "1 open for founder")

	out, prompt, err := runDecisions(t, "y\n", "answer", short, "--as", testFounder, "--option", "approve")
	require.NoError(t, err)
	assert.Contains(t, prompt, `Send answer as founder (user, cli-tty, declared)? [y/N]`)
	assert.Contains(t, out, "Answered "+short+". The asker's inbox has it. State: ANSWERED (awaiting outcome).")

	repeat := mustDecisions(t, "y\n", "answer", short, "--as", testFounder, "--option", "approve")
	assert.Contains(t, repeat, "Already answered (idempotent). State: ANSWERED.")

	card := showCard(t, short)
	require.Len(t, card.Answers, 1)
	assert.Equal(t, "answered", card.State)
	assert.Equal(t, "user", card.Answers[0].Decider.Kind)
	assert.Equal(t, "cli-tty", card.Answers[0].Channel)
	assert.Equal(t, "TEST-1", card.NodeID)

	done := mustDecisions(t, "", "outcome", short, "--as", testAsker, "--applied", "--receipt-ledger", "ledger-1", "--json")
	var res decisionResultJSON
	require.NoError(t, json.Unmarshal([]byte(done), &res))
	assert.Equal(t, "applied", res.State)
	assert.Equal(t, id, res.ID)
	assert.Equal(t, "applied", showCard(t, id).State)
}

func TestDecisionsAnswer_PromptRepeatsQuestionAndAsker(t *testing.T) {
	decisionsFixture(t)
	_, short := raiseOnTicket(t, "Drop the legacy format?")
	out, prompt, err := runDecisions(t, "n\n", "answer", short, "--as", testFounder, "--option", "decline")
	require.ErrorIs(t, err, errDecisionDeclined)
	assert.Contains(t, prompt, short+` "Drop the legacy format?" from agent-a`, "the prompt goes to stderr")
	assert.Empty(t, out, "stdout stays for the result so --json is one document")
	assert.Equal(t, "open", showCard(t, short).State, "a declined confirmation writes nothing")

	_, _, err = runDecisions(t, "", "answer", short, "--as", testFounder, "--option", "decline")
	require.ErrorIs(t, err, errDecisionDeclined, "end of input is not a yes")
}

func TestDecisionsAnswer_ChannelRules(t *testing.T) {
	cases := []struct {
		name     string
		tty      bool
		environ  []string
		extra    []string
		anyCard  bool
		wantCode service.DecisionCode
		wantKind string
		wantChan string
	}{
		{name: "terminal answers as user", tty: true, environ: []string{"LANG=C"}, wantKind: "user", wantChan: "cli-tty"},
		{name: "no terminal is refused", tty: false, wantCode: service.DecisionUserChannel},
		{name: "harness marker is refused", tty: true, environ: []string{"CLAUDECODE=1"}, wantCode: service.DecisionUserChannel},
		{name: "yes on a user card is refused", tty: false, extra: []string{"--yes"}, wantCode: service.DecisionUserChannel},
		{name: "yes on an any card is an agent answer", tty: false, extra: []string{"--yes"}, anyCard: true, wantKind: "agent", wantChan: "cli"},
		{name: "yes at a terminal is still an agent answer", tty: true, extra: []string{"--yes"}, anyCard: true, wantKind: "agent", wantChan: "cli"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decisionsFixture(t)
			raise := []string{}
			if tc.anyCard {
				raise = append(raise, "--answerable-by", "any")
			}
			_, short := raiseOnTicket(t, "Which?", raise...)
			useDecisionEnv(t, tc.tty, tc.environ...)
			args := append([]string{"answer", short, "--as", testFounder, "--option", "approve"}, tc.extra...)
			_, _, err := runDecisions(t, "y\n", args...)
			if tc.wantCode != "" {
				require.Equal(t, tc.wantCode, service.DecisionErrorCode(err), "%v", err)
				assert.Equal(t, "open", showCard(t, short).State)
				return
			}
			require.NoError(t, err)
			card := showCard(t, short)
			require.Len(t, card.Answers, 1)
			assert.Equal(t, tc.wantKind, card.Answers[0].Decider.Kind)
			assert.Equal(t, tc.wantChan, card.Answers[0].Channel)
		})
	}
}

func TestDecisionsAnswer_RecordsEvidence(t *testing.T) {
	decisionsFixture(t)
	_, short := raiseOnTicket(t, "Evidence?")
	mustDecisions(t, "y\n", "answer", short, "--as", testFounder, "--option", "approve")
	svc, err := service.NewDecisionService(service.NewSQLiteDecisionStore(app.store), service.DecisionConfig{Now: func() time.Time { return decisionTestNow }})
	require.NoError(t, err)
	v, err := svc.Show(context.Background(), short, "")
	require.NoError(t, err)
	var ev *model.DecisionEvidence
	for i := range v.Events {
		if a := v.Events[i].Payload.DecisionAnswer; a != nil {
			ev = &a.Evidence
		}
	}
	require.NotNil(t, ev)
	assert.Equal(t, []string{"bash", "tmux"}, ev.Ancestors)
	require.NotNil(t, ev.TTYSession)
	assert.EqualValues(t, 42, *ev.TTYSession)
	assert.Contains(t, ev.MarkersUnset, "CLAUDECODE", "an unset marker is named")
}

func TestDecisionsAnswer_RequiresFullShortID(t *testing.T) {
	decisionsFixture(t)
	_, short := raiseOnTicket(t, "Prefix?")
	for _, ref := range []string{short[:6], "d-", "abc", ""} {
		_, _, err := runDecisions(t, "y\n", "answer", ref, "--as", testFounder, "--option", "approve")
		require.Equal(t, service.DecisionInvalidInput, service.DecisionErrorCode(err), "ref %q: %v", ref, err)
	}
	require.Equal(t, "open", showCard(t, short).State)
	assert.Equal(t, short, showCard(t, short[:6]).ShortID, "show accepts a unique prefix")
}

func TestDecisionsShow_AmbiguousPrefixListsCandidates(t *testing.T) {
	for _, count := range []int{2, 6} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			decisionsFixture(t)
			st := app.store
			node, err := st.GetNode(t.Context(), "TEST-1")
			require.NoError(t, err)
			// Fixed UUIDv7 requests with distinct d-a... labels. Insert
			// backwards to distinguish query order from journal order.
			ids := make([]string, count)
			for i := count - 1; i >= 0; i-- {
				id := fmt.Sprintf("01941f29-7c00-7000-8000-%012d", []int{4, 29, 36, 47, 52, 59}[i])
				ids[i] = id
				require.True(t, strings.HasPrefix(service.DecisionShortID(id), "d-a"))
				body, err := json.Marshal(map[string]any{
					"author_id": "agent-a", "to": "worker", "body": "Review?",
					"decision": map[string]any{
						"v": 1, "kind": "request", "request_key": id, "question": "Review?",
						"ticket": model.DecisionTicket{UID: node.UID, Ancestors: []string{}, Paths: []string{node.ID}, PathMatch: []bool{true}},
					},
				})
				require.NoError(t, err)
				seq := int64(10 + count - i)
				event := &model.SyncEvent{
					EventID: id, ProjectPrefix: "TEST", NodeID: node.ID, UID: node.UID, OpType: model.OpComment,
					Payload: body, WallClockTS: 1735689600000, LamportClock: seq, VectorClock: model.VectorClock{"agent-a": seq},
					AuthorID: "agent-a", AuthorMachineHash: "0123456789abcdef", SyncStatus: model.SyncStatusApplied,
				}
				require.NoError(t, st.WithTx(t.Context(), func(tx *sql.Tx) error {
					return st.IdempotentApply(t.Context(), tx, event)
				}))
				require.Equal(t, "open", showCard(t, id).State)
			}
			_, _, err = runDecisions(t, "", "show", "d-a")
			require.Equal(t, service.DecisionAmbiguousID, service.DecisionErrorCode(err))
			want := []string{service.DecisionShortID(ids[0]), service.DecisionShortID(ids[1])}
			if count == 6 {
				want = ids[:5]
			}
			var detail *service.DecisionError
			require.ErrorAs(t, err, &detail)
			require.Equal(t, "decision id is ambiguous; candidates: "+strings.Join(want, ", "), detail.Msg)
		})
	}
}

func TestDecisionsList_Filters(t *testing.T) {
	decisionsFixture(t)
	_, a := raiseOnTicket(t, "Alpha?", "--key", "k-alpha", "--category", "gate")
	_, b := raiseOnTicket(t, "Beta?")
	mustDecisions(t, "", "withdraw", b, "--as", testAsker, "--reason-code", "no_longer_needed")

	cases := []struct {
		name     string
		args     []string
		want     []string
		wantNone []string
	}{
		{"default hides closed", []string{"--as", testFounder}, []string{a}, []string{b}},
		{"state withdrawn", []string{"--as", testFounder, "--state", "withdrawn"}, []string{b}, []string{a}},
		{"key", []string{"--as", testFounder, "--key", "k-alpha"}, []string{a}, nil},
		{"category", []string{"--as", testFounder, "--category", "gate"}, []string{a}, nil},
		{"other category", []string{"--as", testFounder, "--category", "none"}, nil, []string{a}},
		{"to somebody else", []string{"--as", testFounder, "--to", "someone"}, nil, []string{a}},
		{"all addressees", []string{"--as", "bystander", "--all"}, []string{a}, nil},
		{"bystander sees nothing", []string{"--as", "bystander"}, nil, []string{a}},
		{"since a day", []string{"--as", testFounder, "--since", "24h"}, []string{a}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := mustDecisions(t, "", append([]string{"list"}, tc.args...)...)
			for _, w := range tc.want {
				assert.Contains(t, out, w)
			}
			for _, w := range tc.wantNone {
				assert.NotContains(t, out, w)
			}
		})
	}

	requireDecisionListEnvelope(t, a)

	assert.Equal(t, "1\n", mustDecisions(t, "", "list", "--as", testFounder, "--count"))
	var cnt map[string]int
	require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", "list", "--as", testFounder, "--count", "--json")), &cnt))
	assert.Equal(t, 1, cnt["count"])

	_, _, err := runDecisions(t, "", "list", "--as", testFounder, "--since", "yesterday")
	require.ErrorIs(t, err, model.ErrInvalidInput)
}

func requireDecisionListEnvelope(t *testing.T, a string) {
	t.Helper()
	var doc decisionListJSON
	require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", "list", "--as", testFounder, "--json")), &doc))
	assert.Equal(t, "mtix.decision-list/1", doc.Schema)
	require.Len(t, doc.Items, 1)
	assert.Equal(t, a, doc.Items[0].ShortID)
	assert.Equal(t, 1, doc.Open)
	// List envelope: items, next_cursor, now, synced_at, viewer, legacy.
	assert.Empty(t, doc.NextCursor)
	assert.NotEmpty(t, doc.Now)
	assert.Equal(t, decisionViewerJSON{ID: testFounder, Kind: "user", Channel: "cli-tty"}, doc.Viewer)
	assert.NotNil(t, doc.Legacy, "legacy is an empty list, never null")
	raw := mustDecisions(t, "", "list", "--as", testFounder, "--json")
	assert.Contains(t, raw, `"synced_at": null`)
	assert.Contains(t, raw, `"legacy": []`)
}

func TestDecisionsWithdrawAckAndSetAside(t *testing.T) {
	decisionsFixture(t)
	_, open := raiseOnTicket(t, "Set me aside?")
	_, gone := raiseOnTicket(t, "Withdraw me?")

	out := mustDecisions(t, "", "withdraw", gone, "--as", testAsker, "--reason-code", "no_longer_needed", "--reason", "plans changed")
	assert.Contains(t, out, "Withdrew "+gone+". State: WITHDRAWN.")
	assert.Contains(t, mustDecisions(t, "", "withdraw", gone, "--as", testAsker, "--reason-code", "no_longer_needed"), "Already withdrawn")
	_, _, err := runDecisions(t, "", "withdraw", open, "--as", testFounder, "--reason-code", "x")
	require.Equal(t, service.DecisionNotAsker, service.DecisionErrorCode(err))

	assert.Contains(t, mustDecisions(t, "", "set-aside", open, "--as", testFounder), "Recorded set_aside for "+open)
	list := mustDecisions(t, "", "list", "--as", testFounder)
	assert.NotContains(t, list, open, "a set-aside card leaves the list")
	assert.Contains(t, list, "1 set aside")

	_, _, err = runDecisions(t, "", "ack-closed", open, "--as", testFounder)
	require.Equal(t, service.DecisionInvalidInput, service.DecisionErrorCode(err), "an open card is not closed")
	assert.Contains(t, mustDecisions(t, "", "ack-closed", gone, "--as", testFounder, "--json"), `"kind": "closed"`)
	_, _, err = runDecisions(t, "", "ack-attention", open, "--as", testFounder)
	require.Equal(t, service.DecisionInvalidInput, service.DecisionErrorCode(err))
}

func TestDecisionsOutcome_RefusedAndFlagErrors(t *testing.T) {
	decisionsFixture(t)
	_, short := raiseOnTicket(t, "Refuse me?")
	mustDecisions(t, "y\n", "answer", short, "--as", testFounder, "--option", "approve")

	for _, args := range [][]string{
		{"outcome", short, "--as", testAsker},
		{"outcome", short, "--as", testAsker, "--applied", "--refused"},
		{"outcome", short, "--as", testAsker, "--refused"},
		{"outcome", short, "--as", testAsker, "--applied", "--answer", "nope"},
	} {
		_, _, err := runDecisions(t, "", args...)
		require.Equal(t, service.DecisionInvalidInput, service.DecisionErrorCode(err), "%v: %v", args, err)
	}
	_, _, err := runDecisions(t, "", "outcome", short, "--as", testFounder, "--applied")
	require.Equal(t, service.DecisionNotAsker, service.DecisionErrorCode(err))

	out := mustDecisions(t, "", "outcome", short, "--as", testAsker, "--refused", "--text", "tests fail", "--code", "E1")
	assert.Contains(t, out, "Recorded outcome refused for "+short)
	card := showCard(t, short)
	require.NotNil(t, card.Outcome)
	assert.Equal(t, "tests fail", card.Outcome.Refusal.Text)
}

func TestDecisionsRaise_FlagsAndWarnings(t *testing.T) {
	decisionsFixture(t)
	_, errOut, err := runDecisions(t, "", "raise", "TEST-1", "--as", testAsker, "--to", testFounder, "--question", "No outcome?",
		"--option", `keep="Keep"`, "--requires-outcome=false")
	require.NoError(t, err)
	assert.Contains(t, errOut, "--requires-outcome=false")

	bad := [][]string{
		{"--option", "nolabel"},
		{"--option", `a="A"`, "--input", "b=text"},
		{"--option", `a="A"`, "--input", "a=text:maybe"},
		{"--link", "nourl"},
		{"--source", "novalue"},
	}
	for _, extra := range bad {
		args := append([]string{"raise", "TEST-1", "--as", testAsker, "--to", testFounder, "--question", "Bad?"}, extra...)
		_, _, err := runDecisions(t, "", args...)
		require.Equal(t, service.DecisionInvalidInput, service.DecisionErrorCode(err), "%v: %v", extra, err)
	}

	_, short := raiseOnTicket(t, "Rich?", "--option", `note!="Needs a note"`, "--input", "note=text:required",
		"--recommend", "approve", "--reason", "safe", "--link-open", "review=https://example.org/review",
		"--deadline", "2099-01-01T00:00:00Z", "--source", "run=r1", "--answerer", "deputy")
	card := showCard(t, short)
	require.Len(t, card.Options, 3)
	assert.True(t, card.Options[2].NoteRequired)
	assert.Equal(t, "text", card.Options[2].Input.Type)
	assert.True(t, card.Options[2].Input.Required)
	require.Len(t, card.Links, 1)
	assert.True(t, card.Links[0].OpenBeforeAnswer)
	assert.Equal(t, "r1", card.Source["run"])
	assert.Equal(t, []string{"deputy"}, card.Answerers)
	assert.Equal(t, "approve", card.Recommend.Option)

	raiseAgain := mustDecisions(t, "", "raise", "TEST-1", "--as", testAsker, "--to", testFounder, "--question", "Rich?", "--key", "none")
	assert.Contains(t, raiseAgain, "Raised d-")
}

func TestDecisionsReindexAndIdentity(t *testing.T) {
	decisionsFixture(t)
	_, short := raiseOnTicket(t, "Survives reindex?")
	assert.Contains(t, mustDecisions(t, "", "reindex"), "Decision index rebuilt.")
	assert.Equal(t, short, showCard(t, short).ShortID)

	app.authorID = "cli"
	_, _, err := runDecisions(t, "", "raise", "TEST-1", "--to", testFounder, "--question", "Who?")
	require.Equal(t, service.DecisionIdentityRequired, service.DecisionErrorCode(err))
	list := mustDecisions(t, "", "list", "--all")
	assert.Contains(t, list, short, "an unset identity can still read with --all")
}

func TestDecisionsFreshnessIsDeclared(t *testing.T) {
	for _, p := range []string{"decisions list", "decisions history", "decisions show"} {
		assert.Equal(t, freshnessRead, fixedCommandFreshness(p), p)
	}
	for _, p := range []string{"decisions answer", "decisions raise", "decisions outcome", "decisions withdraw",
		"decisions ack-closed", "decisions ack-attention", "decisions set-aside", "decisions reindex"} {
		assert.Equal(t, freshnessWrite, fixedCommandFreshness(p), p)
	}
}

func TestDecisionSavedAnswerWithUnavailableCard(t *testing.T) {
	res := service.DecisionResult{DecisionID: "decision", EventID: "event", CardUnavailable: true}
	var out bytes.Buffer
	answerText(&out, res, service.DecisionView{})
	require.Contains(t, out.String(), "saved")
	require.Contains(t, out.String(), "mtix decisions show")
	require.Contains(t, out.String(), "event")
	raw, err := json.Marshal(resultJSON(res))
	require.NoError(t, err)
	require.Contains(t, string(raw), `"event_id":"event"`)
	require.Contains(t, string(raw), `"saved":true`)
	require.NotContains(t, string(raw), `"state":`)
}

func TestClosedUnackedIncludesListedViewer(t *testing.T) {
	decisionsFixture(t)
	for _, key := range []string{"alpha", "beta"} {
		id, _ := raiseOnTicket(t, "Proceed?", "--key", key, "--answerer", "delegate")
		mustDecisions(t, "", "withdraw", id, "--as", testAsker, "--reason-code", "no_longer_needed")
	}
	_, err := app.store.WriteDB().ExecContext(t.Context(), `UPDATE decision_local_meta SET baseline_at='2000-01-01T00:00:00Z' WHERE id=1`)
	require.NoError(t, err)
	for _, tc := range []struct {
		viewer string
		count  int
	}{{"delegate", 1}, {"stranger", 0}, {testFounder, 1}} {
		var page decisionListJSON
		require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", "list", "--closed-unacked", "--as", tc.viewer, "--key", "alpha", "--json")), &page))
		require.Len(t, page.Items, tc.count)
		require.Equal(t, tc.count, page.ClosedUnacked)
	}
}
