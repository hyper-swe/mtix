// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

func listDecisions(t *testing.T, api *stubDecisionAPI, query, principal string) (int, map[string]any, string) {
	t.Helper()
	s := newDecisionServer(t, "127.0.0.1", api)
	w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions" + query, principal: principal})
	return w.Code, decodeMap(t, w), w.Body.String()
}

func TestDecisionRESTHistory_Reply_CarriesViewCountsAndClosingTimes(t *testing.T) {
	closed := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	known, unknown := fixtureView(), fixtureView()
	known.ClosedAt = &closed
	api := &stubDecisionAPI{page: service.DecisionPage{Views: []service.DecisionView{known, unknown}, Next: "n", UnknownTimeLeftOut: 2}}
	code, body, _ := listDecisions(t, api, "?view=history&q=%20Merge%20&project=MTIX&state=applied&since=2026-01-01T00:00:00Z&until=2026-12-31T00:00:00Z", "")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "history", body["view"])
	assert.EqualValues(t, 2, body["unknown_time_left_out"])
	assert.EqualValues(t, 0, body["awaiting_outcome"], "zero is said, not left out")
	assert.Equal(t, "n", body["next_cursor"])
	items := body["items"].([]any)
	assert.Equal(t, "2026-12-01T08:00:00Z", items[0].(map[string]any)["closed_at"])
	at, present := items[1].(map[string]any)["closed_at"]
	assert.True(t, present && at == nil, "an unknown time is null, not absent")
	assert.Equal(t, service.DecisionFilter{History: true, Query: "Merge", Project: "MTIX", State: "applied",
		Since: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Until: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)}, api.filter)
}

// plainListGolden is the reply to a list without the history parameters, byte
// for byte as the server gave it before MTIX-219.68 (b1dc90bb), plus the
// closed_by card field of MTIX-219.23, which is not a history change. Do not update
// it together with a history change: a client that never asks for history must
// see no difference.
const plainListGolden = `{"items":[` + `{"schema":"mtix.decision/1","id":"01912345-6789-7abc-8123-123456789abc","short_id":"d-20544a5f","state":"open","flags":[],"view_flags":[],"node_id":"T-1.1","asker":{"id":"asker","kind":"agent"},"to":"user","answerers":[],"answerable_by":"user","question":"Proceed?","context":"","options":[{"id":"yes","label":"Yes","input":{"type":"text","required":true},"note_required":true}],"recommend":null,"links":[{"kind":"review","url":"https://example.com","label":"review","open_before_answer":true}],"missing_required_links":[],"source":{"run":"r"},"requires_outcome":true,"raised_at":"2024-08-05T16:00:36Z","effective_answer":null,"agreeing_answers":[],"conflicting_answers":[],"refused_answers":[],"answers":[],"outcome":null,"withdrawn":null,"superseded_by":[],"invalid_reason":null,"closed_by":null,"now":"2026-10-30T12:00:00Z","timeline":[{"event_id":"01912345-6789-7abc-8123-123456789abc","kind":"request","author":"asker","at":"2024-08-05T16:00:36Z"}]}` +
	`],"next_cursor":"next","now":"2026-10-30T12:00:00Z","viewer":{"id":"founder","kind":"user","channel":"web"},` +
	`"legacy":[{"node_id":"T-2","author":"agent-b","at":"2026-10-01T00:00:00Z","text":"old","reply_hint":"hint"}]}`

func TestDecisionRESTHistory_WithoutItsParameters_ReplyIsByteForByteTheOldOne(t *testing.T) {
	api := &stubDecisionAPI{page: service.DecisionPage{Views: []service.DecisionView{fixtureView()}, Next: "next"}}
	s := newDecisionServer(t, "127.0.0.1", nil)
	s.SetDecisionAPI(api, DecisionRESTConfig{Auth: headerAuth{}, Legacy: func(context.Context) []LegacyDecision {
		return []LegacyDecision{{NodeID: "T-2", Author: "agent-b", At: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Text: "old", ReplyHint: "hint"}}
	}})
	w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions?state=open", principal: "cookie"})
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, plainListGolden, w.Body.String())
	assert.False(t, api.filter.History)
}

func TestDecisionRESTHistory_BadParameters_AreErrorsNotAnUnfilteredList(t *testing.T) {
	long := strings.Repeat("ä", 201)
	for _, query := range []string{
		"?view=", "?view=History", "?view=open", "?q=x", "?q=", "?until=2026-01-01T00:00:00Z", "?project=MTIX",
		"?view=history&q=", "?view=history&q=%20%20", "?view=history&q=" + url.QueryEscape(long), "?view=history&q=%ff",
		"?view=history&until=", "?view=history&until=yesterday", "?view=history&project=",
		"?view=history&state=open", "?view=history&state=conflicted",
	} {
		api := &stubDecisionAPI{}
		s := newDecisionServer(t, "127.0.0.1", api)
		w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions" + query})
		assert.Equal(t, http.StatusBadRequest, w.Code, query)
		assert.Equal(t, "INVALID_INPUT", errCode(t, w), query)
		assert.Empty(t, api.calls, query)
	}
	api := &stubDecisionAPI{}
	code, _, raw := listDecisions(t, api, "?view=history&q="+url.QueryEscape(long[:400]), "")
	require.Equal(t, http.StatusOK, code, raw)
	assert.Equal(t, long[:400], api.filter.Query, "200 characters, not bytes")
}

func TestDecisionRESTHistory_FrontendToken_IsRefusedForEachParameter(t *testing.T) {
	for _, query := range []string{"?view=history", "?view=", "?q=x", "?until=x", "?project=", "?state=nonsense&q=x"} {
		api := &stubDecisionAPI{}
		s := newDecisionServer(t, "127.0.0.1", api)
		w := do(s, decReq{method: http.MethodGet, path: "/api/v1/decisions" + query, principal: "frontend"})
		assert.Equal(t, http.StatusForbidden, w.Code, query)
		assert.Equal(t, codeNotAllowedViaFront, errCode(t, w), query)
		assert.Empty(t, api.calls, query)
	}
	code, _, raw := listDecisions(t, &stubDecisionAPI{}, "?state=open", "frontend")
	assert.Equal(t, http.StatusOK, code, raw)
	code, _, raw = listDecisions(t, &stubDecisionAPI{}, "?view=history", "cookie")
	assert.Equal(t, http.StatusOK, code, raw)
}
