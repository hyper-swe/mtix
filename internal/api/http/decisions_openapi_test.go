// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/hyper-swe/mtix/internal/service"
)

func collectRefs(v any, out *[]string) {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			if s, ok := x.(string); ok && k == "$ref" {
				*out = append(*out, s)
			}
			collectRefs(x, out)
		}
	case []any:
		for _, x := range t {
			collectRefs(x, out)
		}
	}
}

func resolveRef(doc map[string]any, ref string) bool {
	var cur any = doc
	for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		m, ok := cur.(map[string]any)
		if !ok {
			return false
		}
		if cur, ok = m[part]; !ok {
			return false
		}
	}
	return true
}

// TestDecisionOpenAPIMatchesRoutes: the served spec documents exactly the
// decisions routes the router registers, every $ref resolves, and the
// documented examples of the error codes include the adapter-owned ones
// (acceptance 2).
func TestDecisionOpenAPIMatchesRoutes(t *testing.T) {
	s := newDecisionServer(t, "127.0.0.1", &stubDecisionAPI{})
	w := do(s, decReq{method: http.MethodGet, path: "/api/openapi.yaml"})
	require.Equal(t, http.StatusOK, w.Code)
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal(w.Body.Bytes(), &doc))

	documented := map[string]bool{}
	ops := map[string]bool{}
	for p, item := range doc["paths"].(map[string]any) {
		if !strings.HasPrefix(p, "/api/v1/decisions") {
			continue
		}
		for m, op := range item.(map[string]any) {
			documented[strings.ToUpper(m)+" "+p] = true
			id := op.(map[string]any)["operationId"].(string)
			assert.False(t, ops[id], "duplicate operationId "+id)
			ops[id] = true
		}
	}
	registered := map[string]bool{}
	for _, r := range s.Router().Routes() {
		if isDecisionsPath(r.Path) {
			registered[r.Method+" "+strings.ReplaceAll(strings.ReplaceAll(r.Path, ":id", "{id}"), "//", "/")] = true
		}
	}
	assert.Equal(t, registered, documented)
	assert.Len(t, registered, 11)
	assert.True(t, documented["POST /api/v1/decisions/session"])
	assert.True(t, documented["POST /api/v1/decisions/session/proof"])

	var refs []string
	collectRefs(doc, &refs)
	for _, ref := range refs {
		assert.True(t, resolveRef(doc, ref), "unresolved "+ref)
	}
	body := w.Body.String()
	for _, want := range []string{"DecisionCard:", "DecisionList:", "answers:", "NOT_LOOPBACK", "ORIGIN_MISMATCH", "opened_links", "mtix.decision/1"} {
		assert.Contains(t, body, want)
	}
}

// TestDecisionOpenAPI_StatusesAndStates_AreComplete pins what the spec says a
// caller can get from each route, the states it names, and the identity header
// of the asker routes.
func TestDecisionOpenAPI_StatusesAndStates_AreComplete(t *testing.T) {
	s := newDecisionServer(t, "127.0.0.1", &stubDecisionAPI{})
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal(do(s, decReq{method: http.MethodGet, path: "/api/openapi.yaml"}).Body.Bytes(), &doc))
	at := func(v any, keys ...string) any {
		for _, k := range keys {
			m, ok := v.(map[string]any)
			require.True(t, ok, "%v: nothing at %s", keys, k)
			v = m[k]
		}
		return v
	}
	const one = "/api/v1/decisions/{id}"
	ack := []string{"200", "400", "401", "403", "404", "409", "429", "503"}
	for _, tt := range []struct {
		method, path string
		statuses     []string
		asker        bool
	}{
		{"get", "/api/v1/decisions", []string{"200", "304", "400", "403", "429", "503"}, false},
		{"get", one, []string{"200", "304", "403", "404", "409", "429", "503"}, false},
		{"post", "/api/v1/decisions", []string{"200", "201", "400", "403", "404", "409", "429", "503"}, true},
		{"post", one + "/answers", []string{"200", "201", "400", "401", "403", "404", "409", "422", "429", "500", "503"}, false},
		{"post", one + "/outcomes", []string{"200", "201", "400", "403", "404", "409", "422", "429", "503"}, true},
		{"post", one + "/withdraw", []string{"200", "201", "400", "403", "404", "409", "422", "429", "503"}, true},
		{"post", one + "/ack-closed", ack, false},
		{"post", one + "/ack-attention", ack, false},
		{"post", one + "/set-aside", ack, false},
	} {
		name := tt.method + " " + tt.path
		responses, ok := at(doc, "paths", tt.path, tt.method, "responses").(map[string]any)
		require.True(t, ok, name)
		var got []string
		for status := range responses {
			got = append(got, status)
		}
		assert.ElementsMatch(t, tt.statuses, got, name)
		header := map[string]any{"$ref": "#/components/parameters/decisionAgentId"}
		params := at(doc, "paths", tt.path, tt.method, "parameters")
		if tt.asker {
			assert.Contains(t, params, header, name)
		} else {
			assert.NotContains(t, params, header, name)
		}
	}
	assert.Equal(t, "X-Agent-ID", at(doc, "components", "parameters", "decisionAgentId", "name"))

	checkDecisionStateEnums(t, doc, at)
}

func checkDecisionStateEnums(t *testing.T, doc map[string]any, at func(any, ...string) any) {
	t.Helper()
	const one = "/api/v1/decisions/{id}"
	var states []any
	for _, state := range service.DecisionStates() {
		states = append(states, string(state))
	}
	assert.ElementsMatch(t, states, at(doc, "components", "schemas", "DecisionCard", "properties", "state", "enum"))
	list, ok := at(doc, "paths", "/api/v1/decisions", "get", "parameters").([]any)
	require.True(t, ok)
	found := false
	for _, p := range list {
		if at(p, "name") == "state" {
			found = true
			assert.ElementsMatch(t, states, at(p, "schema", "enum"))
		}
	}
	assert.True(t, found, "the list has a state parameter")
}
