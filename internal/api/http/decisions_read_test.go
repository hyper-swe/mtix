// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

func readJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(b, &m))
	return m
}

// additiveCardKeys are the card members the ADR adds after the fixture was cut
// (section 14.1); they may appear beside the schema's own members.
var additiveCardKeys = map[string]bool{"answers": true}

// TestDecisionRESTFixtureContract renders the fixture's card through GET show
// and holds it to docs/schemas/fixtures/resource-open.json and to the schema's
// property and required lists (acceptance 1).
func TestDecisionRESTFixtureContract(t *testing.T) {
	api := &stubDecisionAPI{view: fixtureView()}
	s := newDecisionServer(t, "127.0.0.1", api)
	w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions/" + decTestID})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	got := decodeMap(t, w)
	want := readJSONFile(t, "../../../docs/schemas/fixtures/resource-open.json")
	// raised_at and the timeline time come from the UUIDv7 here, the fixture
	// cut them from a wall clock: both must be RFC 3339.
	for _, v := range []any{got["raised_at"], got["timeline"].([]any)[0].(map[string]any)["at"]} {
		_, err := time.Parse(time.RFC3339, v.(string))
		require.NoError(t, err)
	}
	got["raised_at"], got["timeline"].([]any)[0].(map[string]any)["at"] = want["raised_at"], want["timeline"].([]any)[0].(map[string]any)["at"]
	got["now"] = want["now"]
	delete(got, "answers")
	assert.Equal(t, want, got)

	schema := readJSONFile(t, "../../../docs/schemas/decision-resource-v1.json")
	props := schema["properties"].(map[string]any)
	full := decodeMap(t, w)
	for _, k := range schema["required"].([]any) {
		assert.Contains(t, full, k.(string), "required member missing")
	}
	var extra []string
	for k := range full {
		if _, ok := props[k]; !ok && !additiveCardKeys[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	assert.Empty(t, extra, "members outside decision-resource-v1.json and ADR 14.1")
	assert.Equal(t, []any{}, full["answers"])
}

func TestDecisionRESTShowFlagsAnswersAndNoViewer(t *testing.T) {
	v := fixtureView()
	v.Card.State = service.DecisionConflicted
	v.Card.OutcomeConflict = true
	v.Card.ConflictingAnswers = []string{"a1", "a2"}
	at := time.Date(2026, 10, 30, 12, 5, 0, 0, time.UTC)
	v.Answers = []service.DecisionAnswerView{
		{ID: "a1", Author: "founder", Option: "yes", InputValue: "x", Note: "n", Channel: "web", At: &at, Status: "conflicting"},
		{ID: "a2", Author: "bot", Option: "no", Channel: "cli", Status: "conflicting"},
	}
	v.Flags = &service.DecisionFlags{NeedsAttention: true, NeedsUser: true, SetAside: true}
	api := &stubDecisionAPI{view: v}
	s := newDecisionServer(t, "127.0.0.1", api)

	w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions/d-20544a5f", principal: "cookie"})
	require.Equal(t, http.StatusOK, w.Code)
	got := decodeMap(t, w)
	assert.Equal(t, "founder", api.viewer, "viewer is the session's bound id")
	assert.Equal(t, "d-20544a5f", api.ref)
	assert.Equal(t, []any{"outcome_conflict"}, got["flags"])
	assert.Equal(t, []any{"needs_user", "needs_attention", "set_aside"}, got["view_flags"])
	answers := got["answers"].([]any)
	require.Len(t, answers, 2)
	first := answers[0].(map[string]any)
	assert.Equal(t, "conflicting", first["status"])
	assert.Equal(t, "founder", first["decider"].(map[string]any)["id"])
	assert.Equal(t, "x", first["input_value"])

	w = do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions/" + decTestID})
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "", api.viewer, "no session: no viewer, flags omitted")
}

// MTIX-219.54 test 34: the label stands beside the flag, and only then.
func TestDecisionRESTShow_UnconfirmedAnswer_CarriesTheLabel(t *testing.T) {
	for _, flagged := range []bool{true, false} {
		v := fixtureView()
		v.Flags = &service.DecisionFlags{AnsweredAsYouElsewhere: flagged, SetAside: true}
		s := newDecisionServer(t, "127.0.0.1", &stubDecisionAPI{view: v})
		w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions/" + decTestID, principal: "cookie"})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		got := decodeMap(t, w)
		if !flagged {
			require.Equal(t, []any{"set_aside"}, got["view_flags"])
			require.NotContains(t, got, "view_flag_labels")
			continue
		}
		require.Equal(t, []any{"answered_as_you_elsewhere", "set_aside"}, got["view_flags"])
		require.Equal(t, map[string]any{"answered_as_you_elsewhere": "answered under your id; local origin not confirmed"}, got["view_flag_labels"])
	}
}

func TestDecisionRESTListEnvelope(t *testing.T) {
	api := &stubDecisionAPI{page: service.DecisionPage{Views: []service.DecisionView{fixtureView()}, Next: "cur2"}}
	s := newDecisionServer(t, "127.0.0.1", api)
	synced := time.Date(2026, 10, 30, 11, 59, 0, 0, time.UTC)
	s.decisionCfg.SyncedAt = func(context.Context) *time.Time { return &synced }
	s.decisionCfg.Legacy = func(context.Context) []LegacyDecision {
		return []LegacyDecision{{NodeID: "T-9", Author: "bot", At: synced, Text: "DECISION NEEDED: x", ReplyHint: "mtix comment T-9"}}
	}
	w := do(s, decReq{method: http.MethodGet, principal: "cookie",
		path: "/api/v1/decisions?to=founder&state=open&category=gate-2&since=2026-10-01T00:00:00Z&cursor=cur1&limit=7"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	got := decodeMap(t, w)
	assert.Equal(t, "founder", api.viewer)
	assert.Equal(t, "founder", api.filter.Addressee)
	assert.Equal(t, "open", api.filter.State)
	assert.Equal(t, "gate-2", api.filter.Category)
	assert.Equal(t, "cur1", api.filter.Cursor)
	assert.Equal(t, 7, api.filter.Limit)
	assert.True(t, api.filter.Since.Equal(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)))
	assert.Len(t, got["items"], 1)
	assert.Equal(t, "cur2", got["next_cursor"])
	assert.Equal(t, "2026-10-30T12:00:00Z", got["now"])
	assert.Equal(t, "2026-10-30T11:59:00Z", got["synced_at"])
	assert.Equal(t, map[string]any{"id": "founder", "kind": "user", "channel": "web"}, got["viewer"])
	legacy := got["legacy"].([]any)
	require.Len(t, legacy, 1)
	assert.Equal(t, "mtix comment T-9", legacy[0].(map[string]any)["reply_hint"])
	item := got["items"].([]any)[0].(map[string]any)
	assert.Equal(t, "2026-10-30T12:00:00Z", item["now"])

	// No session and no hub or relay: viewer and synced_at are omitted, legacy is [].
	s.decisionCfg.SyncedAt, s.decisionCfg.Legacy = nil, nil
	api.page.Next = ""
	got = decodeMap(t, do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions"}))
	assert.NotContains(t, got, "viewer")
	assert.NotContains(t, got, "synced_at")
	assert.Equal(t, []any{}, got["legacy"])
	assert.Equal(t, "", got["next_cursor"])
}

// TestDecisionRESTListKeyFilterAndBadQuery: key goes to the service, which
// filters before it cuts the page; the handler drops nothing from the page.
func TestDecisionRESTListKeyFilterAndBadQuery(t *testing.T) {
	api := &stubDecisionAPI{page: service.DecisionPage{Views: []service.DecisionView{fixtureView()}}}
	s := newDecisionServer(t, "127.0.0.1", api)
	got := decodeMap(t, do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions?key=gate-2:abc"}))
	assert.Equal(t, "gate-2:abc", api.filter.Key)
	assert.Len(t, got["items"], 1)

	for _, q := range []string{"since=yesterday", "limit=abc", "limit=-1", "state=opne", "state=OPEN", "state=open,applied"} {
		w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions?" + q})
		assert.Equal(t, http.StatusBadRequest, w.Code, q)
		assert.Equal(t, "INVALID_INPUT", errCode(t, w), q)
	}
	for _, state := range service.DecisionStates() {
		w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions?state=" + string(state)})
		assert.Equal(t, http.StatusOK, w.Code, state)
		assert.Equal(t, string(state), api.filter.State)
	}
	w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions?category=never-used"})
	assert.Equal(t, http.StatusOK, w.Code, "a category is free text")
	assert.Equal(t, "never-used", api.filter.Category)
}

// TestDecisionRESTETag pins section 9.2: a strong ETag over the body minus
// now, and 304 on If-None-Match.
func TestDecisionRESTETag(t *testing.T) {
	api := &stubDecisionAPI{view: fixtureView(), page: service.DecisionPage{Views: []service.DecisionView{fixtureView()}}}
	s := newDecisionServer(t, "127.0.0.1", api)
	for _, path := range []string{"/api/v1/decisions/" + decTestID, "/api/v1/decisions"} {
		w := do(s, decReq{method: http.MethodGet, path: path})
		etag := w.Header().Get("ETag")
		require.Regexp(t, `^"[0-9a-f]{64}"$`, etag, path)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))

		for _, inm := range []string{etag, `W/` + etag, `"zzz", ` + etag, "*"} {
			w2 := do(s, decReq{method: http.MethodGet, path: path, ifNoneMatch: inm})
			assert.Equal(t, http.StatusNotModified, w2.Code, path+" "+inm)
			assert.Empty(t, w2.Body.String())
			assert.Equal(t, etag, w2.Header().Get("ETag"))
		}
		w3 := do(s, decReq{method: http.MethodGet, path: path, ifNoneMatch: `"other"`})
		assert.Equal(t, http.StatusOK, w3.Code)
	}

	// The clock moves, nothing else: same ETag. A content change: new ETag.
	before := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions/" + decTestID}).Header().Get("ETag")
	s.clock = func() time.Time { return fixedNow().Add(time.Hour) }
	w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions/" + decTestID})
	assert.Equal(t, before, w.Header().Get("ETag"), "now is not part of the ETag")
	assert.Equal(t, "2026-10-30T13:00:00Z", decodeMap(t, w)["now"])
	api.view.Card.State = service.DecisionWithdrawn
	assert.NotEqual(t, before, do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions/" + decTestID}).Header().Get("ETag"))
}

// TestDecisionRESTList_BodyCannotBeEncoded_Returns500WithoutETag: a time after
// the year 9999 has no JSON form. Only the Legacy hook can bring one in.
func TestDecisionRESTList_BodyCannotBeEncoded_Returns500WithoutETag(t *testing.T) {
	s := newDecisionServer(t, "127.0.0.1", &stubDecisionAPI{})
	s.decisionCfg.Legacy = func(context.Context) []LegacyDecision {
		return []LegacyDecision{{NodeID: "T-9", At: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}}
	}
	w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions"})
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "INTERNAL_ERROR", errCode(t, w))
	assert.Empty(t, w.Header().Get("ETag"))
}

func TestDecisionRESTUnavailableWithoutService(t *testing.T) {
	s := newDecisionServer(t, "127.0.0.1", nil)
	w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions"})
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "DECISIONS_UNAVAILABLE", errCode(t, w))
}
