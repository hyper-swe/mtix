// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/hyper-swe/mtix/internal/testutil"
)

// decisionRig is one board with a decision service and a registry per author.
type decisionRig struct {
	t    *testing.T
	st   *sqlite.Store
	svc  *service.DecisionService
	regs map[string]*ToolRegistry
}

func newDecisionRig(t *testing.T) *decisionRig {
	t.Helper()
	testutil.OperatorState(t)
	st, err := sqlite.New(filepath.Join(t.TempDir(), "d.db"), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	now := time.Now().UTC()
	require.NoError(t, st.CreateNode(context.Background(), &model.Node{ID: "MTIX-1", Project: "MTIX", Title: "t",
		Status: model.StatusOpen, NodeType: model.NodeTypeEpic, Priority: model.PriorityMedium, Weight: 1,
		CreatedAt: now, UpdatedAt: now, ContentHash: "h"}))
	svc, err := service.NewDecisionService(service.NewSQLiteDecisionStore(st),
		service.DecisionConfig{Now: func() time.Time { return time.Now().UTC() }})
	require.NoError(t, err)
	return &decisionRig{t: t, st: st, svc: svc, regs: map[string]*ToolRegistry{}}
}

func (r *decisionRig) as(author string) *ToolRegistry {
	if reg, ok := r.regs[author]; ok {
		return reg
	}
	reg := NewToolRegistry()
	RegisterDecisionTools(reg, r.svc, WithAuthor(author))
	r.regs[author] = reg
	return reg
}

func (r *decisionRig) call(author, tool, args string) *ToolsCallResult {
	r.t.Helper()
	res, err := r.as(author).Call(context.Background(), tool, json.RawMessage(args))
	require.NoError(r.t, err, tool)
	return res
}

func (r *decisionRig) ok(author, tool, args string) map[string]any {
	r.t.Helper()
	res := r.call(author, tool, args)
	require.False(r.t, res.IsError, "%s: %s", tool, res.Content[0].Text)
	var out map[string]any
	require.NoError(r.t, json.Unmarshal([]byte(res.Content[0].Text), &out))
	return out
}

func raiseArgs(key, answerable string) string {
	return `{"ticket":"MTIX-1","to":"worker","request_key":"` + key + `","question":"Ship it?","answerable_by":"` + answerable +
		`","options":[{"id":"yes","label":"yes"},{"id":"no","label":"no"}]}`
}

func TestDecisionTools_RegisteredWithScopes(t *testing.T) {
	reg := NewToolRegistry()
	RegisterDecisionTools(reg, nil, WithAuthor("a"))
	scopes := map[string]ToolScope{}
	for _, d := range reg.List() {
		scopes[d.Name] = d.Scope
	}
	assert.Equal(t, map[string]ToolScope{
		"mtix_decision_list": ScopeRead, "mtix_decision_show": ScopeRead, "mtix_decision_raise": ScopeWrite,
		"mtix_decision_answer": ScopeWrite, "mtix_decision_outcome": ScopeWrite, "mtix_decision_withdraw": ScopeWrite,
	}, scopes, "no tool exists for the human-only operations")
	reg.SetReadOnly(true)
	assert.Len(t, reg.List(), 2)
	_, err := reg.Call(context.Background(), "mtix_decision_raise", json.RawMessage(`{}`))
	require.ErrorIs(t, err, ErrReadOnly)
}

func TestDecisionTools_RaiseListShow(t *testing.T) {
	r := newDecisionRig(t)
	raised := r.ok("asker", "mtix_decision_raise", raiseArgs("k1", "user"))
	assert.Equal(t, "open", raised["state"])
	short := raised["short_id"].(string)
	assert.Regexp(t, `^d-[0-9a-f]{8}$`, short)

	again := r.ok("asker", "mtix_decision_raise", raiseArgs("k1", "user"))
	assert.Equal(t, true, again["idempotent"], "a retry with the same key is idempotent")

	list := r.ok("worker", "mtix_decision_list", `{"to":"worker","state":"open"}`)
	cards := list["decisions"].([]any)
	require.Len(t, cards, 1)
	assert.Equal(t, short, cards[0].(map[string]any)["short_id"])

	show := r.ok("worker", "mtix_decision_show", `{"id":"`+short+`"}`)
	assert.Equal(t, "agent", show["request"].(map[string]any)["asker"].(map[string]any)["kind"])
	assert.Equal(t, "Ship it?", show["request"].(map[string]any)["question"])
}

func TestDecisionTools_StrictArgsAndRefusals(t *testing.T) {
	r := newDecisionRig(t)
	for _, tc := range []struct{ tool, args string }{
		{"mtix_decision_list", `{"bogus":1}`},
		{"mtix_decision_list", `{"state":"OPEN"}`},
		{"mtix_decision_list", `{"state":""}`},
		{"mtix_decision_list", `{"limit":-1}`},
		{"mtix_decision_list", `{}{}`},
		{"mtix_decision_raise", strings.TrimSuffix(raiseArgs("r", "any"), "}") + `,"supersedes":[]}`},
		{"mtix_decision_raise", strings.TrimSuffix(raiseArgs("r", "any"), "}") + `,"asker":{"kind":"user"}}`},
		{"mtix_decision_answer", `{"id":"x","request_key":"k","decider":{"kind":"user"}}`},
		{"mtix_decision_answer", `{"id":"x","request_key":"k","channel":"cli-tty"}`},
		{"mtix_decision_show", `{"id":"d-00000000","bogus":1}`},
		{"mtix_decision_raise", `{"ticket":"MTIX-1","bogus":1}`},
		{"mtix_decision_answer", `{"id":"x","request_key":"k","extra":true}`},
		{"mtix_decision_outcome", `{"id":"x","extra":true}`},
		{"mtix_decision_withdraw", `{"id":"x","extra":true}`},
		{"mtix_decision_list", `{"limit":"ten"}`},
	} {
		_, callErr := r.as("asker").Call(context.Background(), tc.tool, json.RawMessage(tc.args))
		require.ErrorIs(t, callErr, model.ErrInvalidInput, tc.tool+" "+tc.args)
	}
	res := r.call("asker", "mtix_decision_show", `{}`)
	assert.True(t, res.IsError)
	require.Equal(t, "INVALID_INPUT: missing id", res.Content[0].Text)
	res = r.call("asker", "mtix_decision_show", `{"id":"d-00000000"}`)
	assert.True(t, res.IsError)
	assert.True(t, strings.HasPrefix(res.Content[0].Text, "NOT_FOUND"), res.Content[0].Text)
	_, err := r.as("asker").Call(context.Background(), "mtix_decision_list", json.RawMessage(`{"since":"yesterday"}`))
	require.ErrorIs(t, err, model.ErrInvalidInput)
	res = r.call("", "mtix_decision_raise", raiseArgs("k", "user"))
	assert.True(t, res.IsError)
	assert.Contains(t, res.Content[0].Text, "IDENTITY_REQUIRED", "no configured author is refused")
}

func TestDecisionTools_AnswerOnlyWhenAnswerableByAny(t *testing.T) {
	r := newDecisionRig(t)
	user := r.ok("asker", "mtix_decision_raise", raiseArgs("ku", "user"))["short_id"].(string)
	anyID := r.ok("asker", "mtix_decision_raise", raiseArgs("ka", "any"))["short_id"].(string)

	res := r.call("worker", "mtix_decision_answer", `{"id":"`+user+`","option":"yes","request_key":"a1"}`)
	require.True(t, res.IsError)
	assert.Contains(t, res.Content[0].Text, "USER_CHANNEL_REQUIRED")

	res = r.call("asker", "mtix_decision_answer", `{"id":"`+anyID+`","option":"yes","request_key":"a2"}`)
	require.True(t, res.IsError)
	assert.Contains(t, res.Content[0].Text, "FORBIDDEN_SELF_ANSWER")

	ans := r.ok("worker", "mtix_decision_answer", `{"id":"`+anyID+`","option":"yes","request_key":"a3"}`)
	assert.Equal(t, "answered", ans["state"])
	show := r.ok("worker", "mtix_decision_show", `{"id":"`+anyID+`"}`)
	a := show["answers"].([]any)[0].(map[string]any)
	assert.Equal(t, "mcp", a["channel"])
	assert.Equal(t, "agent", a["decider"].(map[string]any)["kind"])
}

// MTIX-219.54 test 34: the label stands beside the flag, and only then.
func TestDecisionTools_UnconfirmedAnswer_ShowsTheLabel(t *testing.T) {
	r := newDecisionRig(t)
	id := r.ok("asker", "mtix_decision_raise", raiseArgs("k", "any"))["short_id"].(string)
	r.ok("worker", "mtix_decision_answer", `{"id":"`+id+`","option":"yes","request_key":"a"}`)
	own := r.ok("worker", "mtix_decision_show", `{"id":"`+id+`"}`)
	require.Equal(t, false, own["answered_as_you_elsewhere"])
	require.NotContains(t, own, "view_flag_labels")

	_, err := r.st.WriteDB().ExecContext(t.Context(), "DELETE FROM decision_local_proofs")
	require.NoError(t, err)
	label := map[string]any{"answered_as_you_elsewhere": "answered under your id; local origin not confirmed"}
	show := r.ok("worker", "mtix_decision_show", `{"id":"`+id+`"}`)
	require.Equal(t, true, show["answered_as_you_elsewhere"])
	require.Equal(t, label, show["view_flag_labels"])
	cards := r.ok("worker", "mtix_decision_list", `{}`)["decisions"].([]any)
	require.Len(t, cards, 1)
	require.Equal(t, label, cards[0].(map[string]any)["view_flag_labels"])
}

func TestDecisionTools_OutcomeAndWithdraw(t *testing.T) {
	r := newDecisionRig(t)
	id := r.ok("asker", "mtix_decision_raise", raiseArgs("k1", "any"))["short_id"].(string)
	ans := r.ok("worker", "mtix_decision_answer", `{"id":"`+id+`","option":"yes","request_key":"a"}`)

	res := r.call("worker", "mtix_decision_outcome", `{"id":"`+id+`","request_key":"o0","answer":"`+ans["event_id"].(string)+`","result":"applied"}`)
	require.True(t, res.IsError, "only the asker records an outcome")
	assert.Contains(t, res.Content[0].Text, "NOT_ASKER")

	out := r.ok("asker", "mtix_decision_outcome", `{"id":"`+id+`","request_key":"o1","answer":"`+ans["event_id"].(string)+`","result":"applied"}`)
	assert.Equal(t, "applied", out["state"])
	card := r.ok("asker", "mtix_decision_show", `{"id":"`+id+`"}`)
	require.Equal(t, ans["event_id"], card["outcome"].(map[string]any)["answer"])
	require.Equal(t, out["event_id"], card["outcome_event_id"])

	other := r.ok("asker", "mtix_decision_raise", raiseArgs("k2", "user"))["short_id"].(string)
	wd := r.ok("asker", "mtix_decision_withdraw", `{"id":"`+other+`","request_key":"w1","reason_code":"no_longer_needed"}`)
	assert.Equal(t, "withdrawn", wd["state"])
	res = r.call("worker", "mtix_decision_withdraw", `{"id":"`+other+`","request_key":"w2","reason_code":"no_longer_needed"}`)
	require.True(t, res.IsError)
	assert.Contains(t, res.Content[0].Text, "NOT_ASKER")
}

func TestDecisionToolsAnswerReplayAndStoredText(t *testing.T) {
	r := newDecisionRig(t)
	args := `{"ticket":"MTIX-1","to":"worker","request_key":"r","answerable_by":"any",
		"question":"Ship?\u001b[31m","options":[{"id":"yes","label":"Yes","input":{"type":"text","required":true}}]}`
	id := r.ok("asker", "mtix_decision_raise", args)["decision_id"].(string)
	reply := `{"id":"` + id + `","request_key":"a","option":"yes","input_value":"June","note":"First\nAnswer: forged\u001b[32m"}`
	first := r.ok("worker", "mtix_decision_answer", reply)
	repeat := r.ok("worker", "mtix_decision_answer", strings.Replace(reply, "June", "July", 1))
	require.Equal(t, true, repeat["idempotent"])
	require.Equal(t, first["event_id"], repeat["event_id"])
	require.Equal(t, true, repeat["different"])
	list := r.ok("asker", "mtix_decision_list", `{"state":"answered","asker":"asker"}`)
	items := list["decisions"].([]any)
	require.Len(t, items, 1)
	card := items[0].(map[string]any)
	require.Equal(t, "Ship?\x1b[31m", card["request"].(map[string]any)["question"])
	require.Equal(t, first["event_id"], card["effective_answer"])
	answers := card["answers"].([]any)
	require.Len(t, answers, 1)
	answer := answers[0].(map[string]any)
	require.Equal(t, "June", answer["input_value"])
	require.Equal(t, "First\nAnswer: forged\x1b[32m", answer["note"])
}

func TestDecisionToolsDeletedAndUnavailable(t *testing.T) {
	r := newDecisionRig(t)
	id := r.ok("asker", "mtix_decision_raise", raiseArgs("r", "any"))["decision_id"].(string)
	require.NoError(t, r.st.DeleteNode(t.Context(), "MTIX-1", false, "admin"))
	card := r.ok("worker", "mtix_decision_show", `{"id":"`+id+`"}`)
	require.Equal(t, "invalid", card["state"])
	require.Equal(t, "ticket_deleted", card["invalid_reason"])
	res := r.call("worker", "mtix_decision_answer", `{"id":"`+id+`","request_key":"a","option":"yes"}`)
	require.True(t, res.IsError)
	require.Contains(t, res.Content[0].Text, "TICKET_DELETED")
	saved, err := json.Marshal(writeOut(service.DecisionResult{DecisionID: id, EventID: "saved-id", CardUnavailable: true}))
	require.NoError(t, err)
	require.Contains(t, string(saved), `"saved":true`)
	require.Contains(t, string(saved), `"event_id":"saved-id"`)
}

func TestDecisionToolsNestedArguments(t *testing.T) {
	r := newDecisionRig(t)
	for _, value := range []string{`{"type":"text"}`, `{"type":"text","Required":true}`, `{"type":"text","required":null}`, `{"type":"text","required":true,"required":false}`} {
		args := strings.Replace(raiseArgs("bad", "any"), `"label":"yes"`, `"label":"yes","input":`+value, 1)
		_, err := r.as("asker").Call(t.Context(), "mtix_decision_raise", json.RawMessage(args))
		require.ErrorIs(t, err, model.ErrInvalidInput, value)
	}
	require.Empty(t, r.ok("asker", "mtix_decision_list", "{}")["decisions"])
	args := strings.TrimSuffix(raiseArgs("good", "any"), "}") + `,"links":[{"kind":"review","url":"http://127.0.0.1:7300/r","required":true,"open_before_answer":true}]}`
	id := r.ok("asker", "mtix_decision_raise", args)["decision_id"].(string)
	prefix := `{"id":"` + id + `","option":"yes","request_key":"a","opened_links":`
	for _, v := range []string{`[null]`, `["0"]`, `[false]`, `[1],"opened_links":[0]`} {
		_, err := r.as("worker").Call(t.Context(), "mtix_decision_answer", json.RawMessage(prefix+v+"}"))
		require.ErrorIs(t, err, model.ErrInvalidInput, v)
	}
	view, err := r.svc.Show(t.Context(), id, "worker")
	require.NoError(t, err)
	require.Empty(t, view.Answers)
	var n int
	require.NoError(t, r.st.WriteDB().QueryRowContext(t.Context(), "SELECT count(*) FROM agent_inbox_ack").Scan(&n))
	require.Zero(t, n)
	require.Equal(t, "answered", r.ok("worker", "mtix_decision_answer", prefix+"[0]}")["state"])
}

func TestDecisionToolsConflictDoesNotDependOnAttention(t *testing.T) {
	v := service.DecisionView{Card: service.DecisionFoldCard{OutcomeConflict: true, DuplicateKeyConflict: true}}
	for _, flags := range []*service.DecisionFlags{nil, {NeedsAttention: true}, {}} {
		v.Flags = flags
		raw, err := json.Marshal(cardOut(v))
		require.NoError(t, err)
		var m map[string]any
		require.NoError(t, json.Unmarshal(raw, &m))
		require.Equal(t, true, m["outcome_conflict"])
		require.Equal(t, true, m["duplicate_key_conflict"])
		if flags == nil {
			require.NotContains(t, m, "needs_attention")
		} else {
			require.Equal(t, flags.NeedsAttention, m["needs_attention"])
		}
	}
}

func TestDecisionToolsPagination(t *testing.T) {
	r := newDecisionRig(t)
	for _, k := range []string{"one", "two"} {
		r.ok("asker", "mtix_decision_raise", raiseArgs(k, "any"))
	}
	first := r.ok("worker", "mtix_decision_list", `{"limit":1}`)
	cursor := first["next_cursor"].(string)
	next := r.ok("worker", "mtix_decision_list", `{"limit":1,"cursor":"`+cursor+`"}`)
	require.Len(t, next["decisions"], 1)
	require.NotEqual(t, first["decisions"], next["decisions"])
	require.Len(t, r.ok("worker", "mtix_decision_list", `{"limit":201}`)["decisions"], 2)
}

func TestDecisionToolsIndependentFoldFlags(t *testing.T) {
	cases := map[string]service.DecisionFoldCard{
		"key_conflict":           {KeyConflict: true},
		"unsupported_events":     {UnsupportedEvents: true},
		"reopened_after_refusal": {ReopenedAfterRefusal: true},
		"ticket_matched_by_path": {TicketMatchedByPath: true},
		"redacted":               {Redacted: true},
	}
	for key, c := range cases {
		for _, flags := range []*service.DecisionFlags{nil, {}} {
			raw, err := json.Marshal(cardOut(service.DecisionView{Card: c, Flags: flags}))
			require.NoError(t, err)
			var out map[string]any
			require.NoError(t, json.Unmarshal(raw, &out))
			for other := range cases {
				require.Equal(t, key == other, out[other], key, other)
			}
			require.Equal(t, false, out["duplicate_key_conflict"])
		}
	}
}

type failReload struct {
	service.DecisionStore
	fail bool
}

func (f *failReload) WriteDecision(ctx context.Context, w service.DecisionWrite) (service.DecisionWriteResult, error) {
	res, err := f.DecisionStore.WriteDecision(ctx, w)
	f.fail = err == nil && !res.Existing
	return res, err
}
func (f *failReload) LoadDecision(ctx context.Context, id string) (service.DecisionRecord, error) {
	if f.fail {
		f.fail = false
		return service.DecisionRecord{}, errors.New("read failed after commit")
	}
	return f.DecisionStore.LoadDecision(ctx, id)
}

func TestDecisionAnswer_FailedReload_RetryFindsSavedEvent(t *testing.T) {
	r := newDecisionRig(t)
	id := r.ok("asker", "mtix_decision_raise", raiseArgs("r", "any"))["decision_id"].(string)
	svc, err := service.NewDecisionService(&failReload{DecisionStore: service.NewSQLiteDecisionStore(r.st)}, service.DecisionConfig{Now: time.Now})
	require.NoError(t, err)
	r.svc = svc
	args := `{"id":"` + id + `","request_key":"a","option":"yes"}`
	res := r.ok("worker", "mtix_decision_answer", args)
	require.Equal(t, true, res["saved"])
	require.NotContains(t, res, "state")
	require.NotEmpty(t, res["event_id"])
	retry := r.ok("worker", "mtix_decision_answer", args)
	require.Equal(t, true, retry["idempotent"])
	require.Equal(t, res["event_id"], retry["event_id"])
}

func TestDecisionList_OverMaximum_LeavesLastRow(t *testing.T) {
	r := newDecisionRig(t)
	for i := 0; i < 201; i++ {
		r.ok("asker", "mtix_decision_raise", raiseArgs(fmt.Sprintf("row-%d", i), "any"))
	}
	first := r.ok("worker", "mtix_decision_list", `{"limit":201}`)
	require.Len(t, first["decisions"], 200)
	cursor := first["next_cursor"].(string)
	require.NotEmpty(t, cursor)
	next := r.ok("worker", "mtix_decision_list", `{"cursor":"`+cursor+`"}`)
	require.Len(t, next["decisions"], 1)
}

func TestDecisionTools_RaiseRejectsReplacementIDs(t *testing.T) {
	reg := newDecisionRig(t).as("asker")
	found := false
	for _, def := range reg.List() {
		if def.Name == "mtix_decision_raise" {
			found = true
			require.NotContains(t, def.InputSchema.Properties, "supersedes")
			require.Contains(t, def.InputSchema.Properties["key"].Description, "replace")
		}
	}
	require.True(t, found)
	for _, value := range []string{"null", "[]", `["old"]`} {
		args := strings.TrimSuffix(raiseArgs("r", "user"), "}") + `,"supersedes":` + value + "}"
		_, err := reg.Call(t.Context(), "mtix_decision_raise", json.RawMessage(args))
		require.ErrorIs(t, err, model.ErrInvalidInput)
		require.ErrorContains(t, err, "Omit supersedes")
		require.ErrorContains(t, err, "new request_key")
	}
}

func TestDecisionTools_RaiseWarnsOfLittleBackground(t *testing.T) {
	r := newDecisionRig(t)
	raised := r.ok("asker", "mtix_decision_raise", raiseArgs("k1", "user"))
	warnings, ok := raised["warnings"].([]any)
	require.True(t, ok, "warnings is a list: %v", raised)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], raised["short_id"].(string)+" has little background (0 characters)")
	assert.NotContains(t, warnings[0], "--", "a tool caller has no flags")
	for _, args := range []string{raiseArgs("k1", "user"), raiseArgs("k2", "any")} {
		assert.NotContains(t, r.ok("asker", "mtix_decision_raise", args), "warnings", "absent when there are none")
	}
}

// MTIX-219.76: own_answer reaches the service; without it a lost option is refused.
func TestDecisionToolsOwnAnswer(t *testing.T) {
	r := newDecisionRig(t)
	id := r.ok("asker", "mtix_decision_raise", raiseArgs("r", "any"))["decision_id"].(string)

	refused := r.call("worker", "mtix_decision_answer", `{"id":"`+id+`","request_key":"n","note":"wait"}`)
	require.True(t, refused.IsError)
	require.Contains(t, refused.Content[0].Text, "INVALID_INPUT")
	r.ok("worker", "mtix_decision_answer", `{"id":"`+id+`","request_key":"a","own_answer":true,"note":"wait"}`)

	card := r.ok("worker", "mtix_decision_show", `{"id":"`+id+`"}`)
	answers := card["answers"].([]any)
	require.Len(t, answers, 1)
	require.Equal(t, "own", answers[0].(map[string]any)["answer_form"])
}
