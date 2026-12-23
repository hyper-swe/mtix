// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// This file uses only names that exist without MTIX-368, so its tests can be
// shown red on the base.

// TestAdmin_Verify_StatusAndLists verifies POST /api/v1/admin/verify: the body
// names one node or nothing, and the answer says what was found, with 200
// whenever the check ran (FR-6.3, MTIX-368).
func TestAdmin_Verify_StatusAndLists(t *testing.T) {
	const (
		bad     = `UPDATE nodes SET content_hash = 'badhash' WHERE title = 'second'`
		missing = `UPDATE nodes SET content_hash = NULL WHERE title = 'second'`
		one     = `{"id":"TEST-1"}`
		two     = `{"id":"TEST-2"}`
	)
	none, second := []any{}, []any{"TEST-2"}
	for _, tc := range []struct {
		name, setup, body, status string
		total                     float64
		mismatches, noHash        []any
	}{
		{"good, no body", "", "", "ok", 2, none, none},
		{"good, empty object", "", `{}`, "ok", 2, none, none},
		{"good, empty id", "", `{"id":""}`, "ok", 2, none, none},
		{"good, only white space", "", " \n", "ok", 2, none, none},
		{"good, white space after the object", "", "{} \n", "ok", 2, none, none},
		{"mismatch, no body", bad, "", "mismatch", 2, second, none},
		{"mismatch, empty object", bad, `{}`, "mismatch", 2, second, none},
		{"missing, no body", missing, "", "not_checked", 2, none, second},
		{"good node beside a bad one", bad, one, "ok", 1, none, none},
		{"bad node", bad, two, "mismatch", 1, second, none},
		{"bad node, the field in capitals", bad, `{"ID":"TEST-2"}`, "mismatch", 1, second, none},
		{"node without a hash", missing, two, "not_checked", 1, none, second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testServer(t)
			createTestNode(t, s, "first", "TEST")
			createTestNode(t, s, "second", "TEST")
			if tc.setup != "" {
				_, err := s.store.WriteDB().ExecContext(context.Background(), tc.setup)
				require.NoError(t, err)
			}
			w := httptest.NewRecorder()
			s.Router().ServeHTTP(w, apiRequest(http.MethodPost, "/api/v1/admin/verify", tc.body))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var got map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
			assert.Equal(t, tc.status, got["status"])
			assert.Equal(t, tc.status == "ok", got["verified"])
			assert.Equal(t, tc.total, got["total_nodes"])
			assert.Equal(t, tc.mismatches, got["mismatches"])
			assert.Equal(t, tc.noHash, got["no_hash"])
			assert.Equal(t, true, got["uid_unique_ok"])
			if tc.total == 1 {
				assert.NotContains(t, got, "integrity_check", "it is not run for one node")
			} else {
				assert.Equal(t, true, got["integrity_check"], "a hash finding is not a damaged database")
			}
		})
	}
}

// TestAdmin_Verify_NoAnswer_HasAnErrorStatus verifies that a check that did not
// run is not a 200.
func TestAdmin_Verify_NoAnswer_HasAnErrorStatus(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		code       int
	}{
		{"unknown node", `{"id":"TEST-99"}`, http.StatusNotFound},
		{"body is not JSON", `{"id":`, http.StatusBadRequest},
		{"id is not a string", `{"id":7}`, http.StatusBadRequest},
		{"a second object", `{}{"id":"TEST-99"}`, http.StatusBadRequest},
		{"text after the object", `{} x`, http.StatusBadRequest},
		{"null is no object", `null`, http.StatusBadRequest},
		{"a list is no object", `[]`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testServer(t)
			w := httptest.NewRecorder()
			s.Router().ServeHTTP(w, apiRequest(http.MethodPost, "/api/v1/admin/verify", tc.body))
			assert.Equal(t, tc.code, w.Code, w.Body.String())
		})
	}
}

// TestAdmin_Verify_UnclearBody_Is400 verifies that a body that does not name one
// node, or the whole board, beyond doubt is refused. TEST-1 is good and TEST-2
// is not, so each guess would give another answer (FR-6.3, MTIX-368).
func TestAdmin_Verify_UnclearBody_Is400(t *testing.T) {
	s := testServer(t)
	createTestNode(t, s, "first", "TEST")
	createTestNode(t, s, "second", "TEST")
	_, err := s.store.WriteDB().ExecContext(context.Background(), `UPDATE nodes SET content_hash = 'badhash' WHERE title = 'second'`)
	require.NoError(t, err)
	for _, body := range []string{
		`{"id":"TEST-2","id":"TEST-1"}`, `{"id":"TEST-1","id":"TEST-2"}`, `{"id":"TEST-1","id":"TEST-1"}`,
		`{"id":"TEST-2","ID":"TEST-1"}`, `{"Id":"TEST-1","id":"TEST-2"}`, `{"\u0069d":"TEST-2","id":"TEST-1"}`,
		`{"id":"TEST-2","id":""}`, `{"id":"TEST-2","id":null}`,
		`{"id":null}`, `{"ID":null}`, `{"id":7}`, `{"id":true}`, `{"id":["TEST-2"]}`, `{"id":{"id":"TEST-2"}}`,
		`{"node":"TEST-2"}`, `{"id":"TEST-1","node":"TEST-2"}`, `{"ids":["TEST-2"]}`,
	} {
		t.Run(body, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.Router().ServeHTTP(w, apiRequest(http.MethodPost, "/api/v1/admin/verify", body))
			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.NotContains(t, w.Body.String(), "verified")
		})
	}
}
