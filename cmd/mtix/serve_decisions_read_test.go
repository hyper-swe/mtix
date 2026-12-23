// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// startServeCommand runs the real serve command with args plus a free --port.
func startServeCommand(t *testing.T, args ...string) (base string) {
	t.Helper()
	mtixDir, err := findMtixDir()
	require.NoError(t, err)
	port, _ := startServeRun(t, mtixDir, func(port int) error {
		cmd := newServeCmd()
		cmd.SetArgs(append([]string{"--port", strconv.Itoa(port)}, args...))
		return cmd.Execute()
	})
	return "http://127.0.0.1:" + strconv.Itoa(port)
}

// serveReply is one answer of the running server.
type serveReply struct {
	status int
	header http.Header
	body   map[string]any
}

func (r serveReply) code() string {
	e, _ := r.body["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

// callServe sends one request over the network to the running server.
func callServe(t *testing.T, method, url, body string, headers map[string]string) serveReply {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	require.NoError(t, err)
	for k, v := range headers {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	out := serveReply{status: res.StatusCode, header: res.Header}
	_ = json.Unmarshal(raw, &out.body) // a body that is not JSON leaves it nil
	return out
}

// decisionFixture is an answered decision on a real board.
type decisionFixture struct{ svc *service.DecisionService }

func newDecisionFixture(t *testing.T) decisionFixture {
	t.Helper()
	svc, err := service.NewDecisionService(service.NewSQLiteDecisionStore(app.store),
		service.DecisionConfig{Now: func() time.Time { return time.Now().UTC() }})
	require.NoError(t, err)
	return decisionFixture{svc}
}

// raise asks under the decision key. A request key takes no colon, a decision key does.
func (f decisionFixture) raise(t *testing.T, ticket, key string) string {
	t.Helper()
	res, err := f.svc.Raise(context.Background(), service.RaiseRequest{Author: "agent-a", TicketID: ticket, To: "founder", RequestKey: "raise-" + strings.ReplaceAll(key, ":", "-"),
		Request: model.DecisionRequest{Question: "Merge it?", Key: key, Asker: model.DecisionActor{Kind: "agent"}, AnswerableBy: "user",
			Options: []model.DecisionOption{{ID: "yes", Label: "Yes"}, {ID: "no", Label: "No"}}}})
	require.NoError(t, err)
	return res.EventID
}

func (f decisionFixture) answer(t *testing.T, id string) string {
	t.Helper()
	res, err := f.svc.Answer(context.Background(), service.AnswerRequest{Ref: id, Author: "founder", RequestKey: "answer-" + id,
		Answer: model.DecisionAnswer{Option: "yes", Decider: model.DecisionActor{Kind: "user"}, Channel: "cli-tty"}})
	require.NoError(t, err)
	return res.EventID
}

// Seed in reverse chronological order so row order cannot stand in for
// request time. Both IDs encode fixed UUIDv7 milliseconds.
func seedFixedDecision(t *testing.T, ticket, id, key string, ms, seq int64) {
	t.Helper()
	ctx := t.Context()
	st := app.store
	node, err := st.GetNode(ctx, ticket)
	require.NoError(t, err)
	payload, err := json.Marshal(map[string]any{
		"author_id": testAsker, "to": testFounder, "body": "Merge it?",
		"decision": model.DecisionPayload{
			DecisionHeader: model.DecisionHeader{V: 1, Kind: "request", RequestKey: id},
			DecisionRequest: &model.DecisionRequest{Question: "Merge it?", Key: key, Asker: model.DecisionActor{Kind: "agent"},
				AnswerableBy: "user", RequiresOutcome: true,
				Options: []model.DecisionOption{{ID: "approve", Label: "Merge it"}, {ID: "decline", Label: "Do not merge"}},
				Ticket:  model.DecisionTicket{UID: node.UID, Ancestors: []string{}, Paths: []string{node.ID}, PathMatch: []bool{true}}},
		},
	})
	require.NoError(t, err)
	event := &model.SyncEvent{
		EventID: id, ProjectPrefix: node.Project, NodeID: node.ID, UID: node.UID, OpType: model.OpComment,
		Payload: payload, WallClockTS: ms, LamportClock: seq, VectorClock: model.VectorClock{"agent-a": seq},
		AuthorID: "agent-a", AuthorMachineHash: "0123456789abcdef", SyncStatus: model.SyncStatusApplied,
	}
	require.NoError(t, st.WithTx(ctx, func(tx *sql.Tx) error { return st.IdempotentApply(ctx, tx, event) }))
}

// TestServeCommand_Decisions_ListAndShowAnswer: the real serve command answers
// list and show with the board's cards, the ticket id, the key filter over
// pages and the ETag, and refuses a page of another local port.
func TestServeCommand_Decisions_ListAndShowAnswer(t *testing.T) {
	initTestApp(t)
	ticket := newURLTestNode(t)
	const older = "01941f29-7c00-7000-8000-000000000004"
	const newer = "01941f29-7c01-7000-8000-000000000029"
	seedFixedDecision(t, ticket, newer, "other", 1735689600001, 11)
	seedFixedDecision(t, ticket, older, "gate-2:abc", 1735689600000, 12)
	base := startServeCommand(t)
	list := base + "/api/v1/decisions"

	r := callServe(t, http.MethodGet, list, "", nil)
	require.Equal(t, http.StatusOK, r.status, r.body)
	items, _ := r.body["items"].([]any)
	require.Len(t, items, 2)
	first, _ := items[0].(map[string]any)
	assert.Equal(t, newer, first["id"])
	assert.Equal(t, ticket, first["node_id"])
	assert.Equal(t, "open", first["state"])
	assert.NotContains(t, r.body, "viewer", "no session on this server")

	r = callServe(t, http.MethodGet, list+"?limit=1&key=gate-2:abc", "", nil)
	items, _ = r.body["items"].([]any)
	require.Len(t, items, 1, "the match is not on the first unfiltered page")
	first, _ = items[0].(map[string]any)
	assert.Equal(t, older, first["id"])

	show := list + "/" + service.DecisionShortID(older)
	r = callServe(t, http.MethodGet, show, "", map[string]string{"Origin": base})
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.Equal(t, older, r.body["id"])
	assert.Equal(t, ticket, r.body["node_id"])
	etag := r.header.Get("ETag")
	require.NotEmpty(t, etag)
	r = callServe(t, http.MethodGet, show, "", map[string]string{"If-None-Match": etag})
	assert.Equal(t, http.StatusNotModified, r.status)

	for _, url := range []string{list, show} {
		r = callServe(t, http.MethodGet, url, "", map[string]string{"Origin": "http://127.0.0.1:1"})
		assert.Equal(t, http.StatusForbidden, r.status, url)
		assert.Equal(t, "ORIGIN_MISMATCH", r.code(), url)
		assert.Empty(t, r.header.Get("Access-Control-Allow-Origin"), url)
	}
}

// storedDecisionRows counts everything a decision change could write.
func storedDecisionRows(t *testing.T) (events, acks int) {
	t.Helper()
	require.NoError(t, app.store.QueryRow(context.Background(), "SELECT COUNT(*) FROM sync_events").Scan(&events))
	require.NoError(t, app.store.QueryRow(context.Background(), "SELECT COUNT(*) FROM decision_acks").Scan(&acks))
	return events, acks
}

// TestServeCommand_DecisionChanges_AreAllRefused: through the real serve
// command no change route does anything before MTIX-219.19. Each row is a
// request that the service would take from the asker or the person asked.
func TestServeCommand_DecisionChanges_AreAllRefused(t *testing.T) {
	initTestApp(t)
	t.Setenv("HOME", t.TempDir())
	ticket := newURLTestNode(t)
	f := newDecisionFixture(t)
	open, answered := f.raise(t, ticket, "open"), f.raise(t, ticket, "answered")
	answer := f.answer(t, answered)
	events, acks := storedDecisionRows(t)
	base := startServeCommand(t)
	root := base + "/api/v1/decisions"

	for _, tc := range []struct{ name, author, url, body string }{
		{"raise", "agent-a", root, `{"ticket_id":"` + ticket + `","to":"founder","request_key":"r1","request":{"question":"Q?","answerable_by":"user",` +
			`"asker":{"kind":"agent"},"options":[{"id":"yes","label":"Yes"},{"id":"no","label":"No"}]}}`},
		{"answers", "founder", root + "/" + open + "/answers", `{"option":"yes","request_key":"a1"}`},
		{"outcomes", "agent-a", root + "/" + answered + "/outcomes", `{"answer":"` + answer + `","result":"applied","request_key":"o1"}`},
		{"withdraw", "agent-a", root + "/" + open + "/withdraw", `{"request_key":"w1","reason_code":"other","reason":"r"}`},
		{"ack-closed", "founder", root + "/" + open + "/ack-closed", ""},
		{"ack-attention", "founder", root + "/" + open + "/ack-attention", ""},
		{"set-aside", "founder", root + "/" + open + "/set-aside", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, origin := range []string{"", base} {
				r := callServe(t, http.MethodPost, tc.url, tc.body, map[string]string{"Origin": origin, "X-Agent-ID": tc.author,
					"X-Requested-With": "mtix", "Content-Type": "application/json"})
				status, code := http.StatusServiceUnavailable, "DECISIONS_UNAVAILABLE"
				if runtime.GOOS != "windows" && tc.name != "raise" && tc.name != "outcomes" && tc.name != "withdraw" {
					status, code = http.StatusUnauthorized, "SESSION_REQUIRED"
					if origin == "" {
						status, code = http.StatusForbidden, "ORIGIN_MISMATCH"
					}
				}
				assert.Equal(t, status, r.status, "origin=%q", origin)
				assert.Equal(t, code, r.code(), "origin=%q", origin)
			}
			gotEvents, gotAcks := storedDecisionRows(t)
			assert.Equal(t, events, gotEvents, "no journal event")
			assert.Equal(t, acks, gotAcks, "no acknowledgement")
		})
	}
}

// TestServeCommand_NetworkBind_DecisionsAreRefused: on a network bind the
// right bearer token opens the server, but not the decisions routes.
func TestServeCommand_NetworkBind_DecisionsAreRefused(t *testing.T) {
	state := alertDoctorFixture(t)
	id := newDecisionFixture(t).raise(t, newURLTestNode(t), "k")
	base := startServeCommand(t, "--addr", "0.0.0.0", "--insecure-bind")
	token, present, err := readServeToken(state)
	require.NoError(t, err)
	require.True(t, present)
	auth := map[string]string{"Authorization": "Bearer " + token, "X-Requested-With": "mtix"}

	assert.Equal(t, http.StatusOK, callServe(t, http.MethodGet, base+"/health", "", auth).status, "the token works")
	assert.Equal(t, http.StatusUnauthorized, callServe(t, http.MethodGet, base+"/api/v1/decisions", "", nil).status)
	for _, r := range []struct{ method, path string }{
		{http.MethodGet, ""}, {http.MethodGet, "/" + id}, {http.MethodPost, "/" + id + "/withdraw"},
	} {
		got := callServe(t, r.method, base+"/api/v1/decisions"+r.path, "", auth)
		assert.Equal(t, http.StatusForbidden, got.status, r.method+" "+r.path)
		assert.Equal(t, "NOT_LOOPBACK", got.code(), r.method+" "+r.path)
	}
}

func TestServeCommand_DecisionSnapshot(t *testing.T) {
	initTestApp(t)
	ticket := newURLTestNode(t)
	id := newDecisionFixture(t).raise(t, ticket, "gate-2:read")
	require.NoError(t, app.store.WithTx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), "UPDATE sync_events SET node_id='' WHERE event_id=?", id)
		return err
	}))
	list := startServeCommand(t) + "/api/v1/decisions"
	for _, url := range []string{list, list + "/" + id} {
		r := callServe(t, http.MethodGet, url, "", nil)
		require.GreaterOrEqual(t, r.status, http.StatusInternalServerError, r.body)
		require.Empty(t, r.header.Get("ETag"))
	}
}
