// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// This file uses only names that exist without MTIX-368, so its tests can be
// shown red on the base.

// Statements that bring a board of two good tasks into each state.
var (
	verifyBadHash   = []string{`UPDATE nodes SET content_hash = 'badhash' WHERE id = 'TEST-2'`}
	verifyNullHash  = []string{`UPDATE nodes SET content_hash = NULL WHERE id = 'TEST-2'`}
	verifyEmptyHash = []string{`UPDATE nodes SET content_hash = '' WHERE id = 'TEST-2'`}
	verifyBothKinds = []string{verifyBadHash[0], `UPDATE nodes SET content_hash = NULL WHERE id = 'TEST-1'`}
	verifyBadLabels = []string{verifyBadHash[0], `UPDATE nodes SET labels = '{' WHERE id = 'TEST-1'`}
	verifySharedUID = []string{`DROP INDEX idx_nodes_uid`,
		`UPDATE nodes SET uid = (SELECT uid FROM nodes WHERE id = 'TEST-1') WHERE id = 'TEST-2'`}
	verifyDeletedBad = []string{verifyBadHash[0], `UPDATE nodes SET deleted_at = '2026-12-17T08:00:00Z' WHERE id = 'TEST-2'`}
	// integrity_check reports a row that breaks a CHECK constraint, while every
	// table stays readable. The writer pool has one connection, so the PRAGMA
	// holds for the INSERT.
	verifyDamage = []string{`CREATE TABLE verify_damage (x INTEGER CHECK (x > 0))`,
		`PRAGMA ignore_check_constraints = ON`, `INSERT INTO verify_damage VALUES (-1)`, `PRAGMA ignore_check_constraints = OFF`}
)

// verifyCase is one state of the board with the answer that text, JSON, the
// exit code and REST must all give.
type verifyCase struct {
	name       string
	setup      []string
	id         string
	status     string // the start of the JSON field
	exit       int
	mismatches []any
	noHash     []any
	text       []string
	notText    []string
}

func verifyCases() []verifyCase {
	none := []any{}
	two := []any{"TEST-2"}
	const allOK, notChecked, sound = "All content hashes verified OK", "NOT CHECKED", "All node uids unique"
	return []verifyCase{
		{"board good", nil, "", "ok", 0, none, none,
			[]string{"Checked 2 nodes", allOK, sound, "soft-deleted tasks are not checked"}, []string{"FAILURE", notChecked}},
		{"board mismatch", verifyBadHash, "", "mismatch", 2, two, none,
			[]string{"INTEGRITY FAILURE: 1 nodes", "  - TEST-2\n", "git history of .mtix/tasks.json first", "Do not edit it"}, []string{allOK, notChecked}},
		{"board NULL hash", verifyNullHash, "", "not_checked", 2, none, two,
			[]string{"NOT CHECKED: 1 nodes", "  - TEST-2\n"}, []string{allOK, "FAILURE"}},
		{"board empty hash", verifyEmptyHash, "", "not_checked", 2, none, two, []string{notChecked}, []string{allOK, "FAILURE"}},
		{"board mismatch wins over missing", verifyBothKinds, "", "mismatch", 2, two, []any{"TEST-1"},
			[]string{"INTEGRITY FAILURE: 1 nodes", "NOT CHECKED: 1 nodes"}, []string{allOK}},
		{"board broken labels do not end the check", verifyBadLabels, "", "mismatch", 2, []any{"TEST-1", "TEST-2"}, none,
			[]string{"INTEGRITY FAILURE: 2 nodes", "  - TEST-1\n", "  - TEST-2\n", sound}, []string{allOK, notChecked}},
		{"board shared uid", verifySharedUID, "", "mismatch", 2, none, none,
			[]string{allOK, "INTEGRITY FAILURE: nodes share a uid"}, []string{sound}},
		{"board soft-deleted task is left out", verifyDeletedBad, "", "ok", 0, none, none,
			[]string{"Checked 1 nodes", allOK}, []string{"FAILURE"}},
		{"board damaged", verifyDamage, "", "CHECK constraint failed", 4, none, none,
			[]string{"the database is damaged: CHECK constraint failed", allOK, sound}, nil},
		{"board damaged with a mismatch", append(append([]string{}, verifyDamage...), verifyBadHash...), "", "CHECK constraint failed", 4, two, none,
			[]string{"the database is damaged", "INTEGRITY FAILURE: 1 nodes"}, []string{allOK}},
		{"node good", verifyBadHash, "TEST-1", "ok", 0, none, none,
			[]string{"Checked TEST-1\n", allOK, "Its uid is not shared"}, []string{"FAILURE", "database", "soft-deleted"}},
		{"node mismatch", verifyBadHash, "TEST-2", "mismatch", 2, two, none,
			[]string{"INTEGRITY FAILURE", "  - TEST-2\n"}, []string{allOK}},
		{"node broken labels", verifyBadLabels, "TEST-1", "mismatch", 2, []any{"TEST-1"}, none,
			[]string{"INTEGRITY FAILURE", "  - TEST-1\n"}, []string{allOK}},
		{"node missing hash", verifyNullHash, "TEST-2", "not_checked", 2, none, two, []string{notChecked}, []string{allOK, "FAILURE"}},
		{"node shared uid", verifySharedUID, "TEST-1", "mismatch", 2, none, none,
			[]string{"INTEGRITY FAILURE: nodes share a uid"}, []string{"not shared"}},
		{"node says nothing about a damaged database", verifyDamage, "TEST-1", "ok", 0, none, none,
			[]string{"Checked TEST-1\n"}, []string{"damaged"}},
	}
}

// verifyBoard makes a board of two good tasks and applies the statements.
func verifyBoard(t *testing.T, setup []string) {
	t.Helper()
	initTestApp(t)
	captureStdout(t, func() {
		require.NoError(t, runCreate("First", "", "", 3, "one", "", "", "", ""))
		require.NoError(t, runCreate("Second", "", "", 3, "two", "", "", "", ""))
	})
	for _, stmt := range setup {
		_, err := app.store.WriteDB().ExecContext(context.Background(), stmt)
		require.NoError(t, err, stmt)
	}
}

// verifyOutput runs a verify and returns what it printed and its exit code.
func verifyOutput(t *testing.T, jsonMode bool, run func() error) (string, int) {
	t.Helper()
	app.jsonOutput = jsonMode
	defer func() { app.jsonOutput = false }()
	var err error
	out := captureStdout(t, func() { err = run() })
	return out, exitCodeForError(err)
}

// TestRunVerify_EachState_TextJSONAndExitCodeAgree verifies that the report is
// printed in full, that JSON mode prints one document, and that the exit code
// says what the report says (FR-3.7, MTIX-368).
func TestRunVerify_EachState_TextJSONAndExitCodeAgree(t *testing.T) {
	for _, tc := range verifyCases() {
		t.Run(tc.name, func(t *testing.T) {
			verifyBoard(t, tc.setup)
			run := func() error { return runVerify(tc.id) }

			text, exit := verifyOutput(t, false, run)
			assert.Equal(t, tc.exit, exit, text)
			for _, want := range tc.text {
				assert.Contains(t, text, want)
			}
			for _, not := range tc.notText {
				assert.NotContains(t, text, not)
			}

			raw, exit := verifyOutput(t, true, run)
			assert.Equal(t, tc.exit, exit, raw)
			var got map[string]any
			require.NoError(t, json.Unmarshal([]byte(raw), &got), "stdout must be one JSON document: %s", raw)
			status, _ := got["status"].(string)
			assert.True(t, strings.HasPrefix(status, tc.status), "status %q", status)
			assert.Equal(t, tc.exit == 0, got["verified"])
			assert.Equal(t, tc.mismatches, got["mismatches"])
			assert.Equal(t, tc.noHash, got["no_hash"])
			integrity, ran := got["integrity_check"]
			assert.Equal(t, tc.id == "", ran, "integrity_check belongs to the whole board only")
			if ran {
				assert.Equal(t, tc.exit != 4, integrity)
			}
			if tc.id != "" {
				assert.Equal(t, tc.id, got["id"])
				assert.Contains(t, got, "content_hash")
			}
		})
	}
}

// TestRunVerify_MismatchBeyond10000Nodes_IsFound verifies that the whole board
// is checked: on a board of 10001 tasks the only wrong one is the last of the
// scan, by id and by seq. The ids have one width, so that both orders agree.
func TestRunVerify_MismatchBeyond10000Nodes_IsFound(t *testing.T) {
	initTestApp(t)
	began := time.Now()
	_, err := app.store.WriteDB().ExecContext(context.Background(), `
		INSERT INTO nodes (id, depth, seq, project, title, priority, content_hash, created_at, updated_at)
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 10001)
		SELECT printf('TEST-%05d', i), 0, i, 'TEST', 'Same', CASE i WHEN 10001 THEN 5 ELSE 3 END,
		       CASE i WHEN 10001 THEN 'badhash' ELSE ? END, '2026-12-17T08:00:00Z', '2026-12-17T08:00:00Z'
		FROM n`, model.ComputeContentHash("Same", "", "", "", nil))
	require.NoError(t, err)
	t.Logf("10001 nodes made in %s", time.Since(began))
	for _, query := range []string{
		`SELECT id FROM nodes WHERE deleted_at IS NULL ORDER BY id LIMIT 1 OFFSET 10000`,
		`SELECT id FROM nodes WHERE deleted_at IS NULL ORDER BY seq LIMIT 1 OFFSET 10000`,
	} {
		var last string
		require.NoError(t, app.store.ReadDB().QueryRowContext(context.Background(), query).Scan(&last))
		require.Equal(t, "TEST-10001", last, "the wrong node must be the last one: %s", query)
	}

	raw, exit := verifyOutput(t, true, func() error { return runVerify("") })
	assert.Equal(t, 2, exit)
	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &got))
	assert.Equal(t, float64(10001), got["total_nodes"])
	assert.Equal(t, []any{"TEST-10001"}, got["mismatches"])
}

// TestRunVerify_NoSuchNode_IsNotFoundAndPrintsNothing covers an unknown and a
// soft-deleted id: exit 1, as before MTIX-368.
func TestRunVerify_NoSuchNode_IsNotFoundAndPrintsNothing(t *testing.T) {
	verifyBoard(t, verifyDeletedBad)
	for _, id := range []string{"TEST-99", "TEST-2"} {
		var err error
		out := captureStdout(t, func() { err = runVerify(id) })
		require.ErrorIs(t, err, model.ErrNotFound, id)
		assert.Equal(t, 1, exitCodeForError(err))
		assert.Empty(t, out)
	}
}

// serverPort returns the port of a test server.
func serverPort(t *testing.T, srv *httptest.Server) int {
	t.Helper()
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	port, err := strconv.Atoi(u.Port())
	require.NoError(t, err)
	return port
}

// verifyArgs are the command line arguments for an id, none for the board.
func verifyArgs(id string) []string {
	if id == "" {
		return nil
	}
	return []string{id}
}

// TestRouteVerify_RealServer_GivesTheLocalAnswer verifies that REST, the routed
// command and the local command agree on each state (FR-14.1b, MTIX-368). The
// server is the one that `mtix serve` builds.
func TestRouteVerify_RealServer_GivesTheLocalAnswer(t *testing.T) {
	for _, tc := range verifyCases() {
		t.Run(tc.name, func(t *testing.T) {
			verifyBoard(t, tc.setup)
			srv := httptest.NewServer(newServeServer(serveServices(), serveConfig("127.0.0.1", 0), time.Now).Router())
			defer srv.Close()
			port := serverPort(t, srv)

			var localJSON string
			for _, jsonMode := range []bool{false, true} {
				local, localExit := verifyOutput(t, jsonMode, func() error { return runVerify(tc.id) })
				routed, routedExit := verifyOutput(t, jsonMode, func() error { return routeToServer(newVerifyCmd(), verifyArgs(tc.id), port) })
				assert.Equal(t, local, routed)
				assert.Equal(t, localExit, routedExit)
				assert.Equal(t, tc.exit, routedExit)
				localJSON = local
			}

			body, err := json.Marshal(map[string]string{"id": tc.id})
			require.NoError(t, err)
			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/api/v1/admin/verify", strings.NewReader(string(body)))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Requested-With", "mtix")
			resp, err := srv.Client().Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			answer, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.JSONEq(t, localJSON, string(answer))
		})
	}
}

// TestVerify_DamagedPage_LocalAndRoutedReportAndExit4 verifies that a damaged
// page of the nodes table ends with a report and exit 4, for the board and for
// one task, in the local and in the routed command. The page is overwritten in
// the file of the open store, after all pages were moved there from the WAL.
func TestVerify_DamagedPage_LocalAndRoutedReportAndExit4(t *testing.T) {
	for name, id := range map[string]string{"board": "", "one task": "TEST-1"} {
		t.Run(name, func(t *testing.T) {
			verifyBoard(t, nil)
			ctx, db := context.Background(), app.store.WriteDB()
			var path string
			var root, size, busy, logged, moved int64
			require.NoError(t, db.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path))
			require.NoError(t, db.QueryRowContext(ctx,
				`SELECT rootpage, (SELECT page_size FROM pragma_page_size) FROM sqlite_schema WHERE name = 'nodes'`).Scan(&root, &size))
			app.store.ReadDB().SetMaxIdleConns(0) // each read starts with an empty page cache
			require.NoError(t, db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logged, &moved))
			require.Zero(t, busy, "the checkpoint must be complete")
			f, err := os.OpenFile(path, os.O_RDWR, 0) //nolint:gosec // test-owned temp file
			require.NoError(t, err)
			_, err = f.WriteAt(bytes.Repeat([]byte{0xff}, int(size)), (root-1)*size)
			require.NoError(t, err)
			require.NoError(t, f.Close())

			srv := httptest.NewServer(newServeServer(serveServices(), serveConfig("127.0.0.1", 0), time.Now).Router())
			defer srv.Close()
			port := serverPort(t, srv)
			for _, jsonMode := range []bool{false, true} {
				local, localExit := verifyOutput(t, jsonMode, func() error { return runVerify(id) })
				routed, routedExit := verifyOutput(t, jsonMode, func() error { return routeToServer(newVerifyCmd(), verifyArgs(id), port) })
				assert.Equal(t, 4, localExit, local)
				assert.Equal(t, 4, routedExit, routed)
				assert.Equal(t, local, routed)
				if !jsonMode {
					assert.Contains(t, local, "INTEGRITY FAILURE: the database is damaged")
					assert.Contains(t, local, "NOT FINISHED")
					assert.NotContains(t, local, "verified OK")
					continue
				}
				var got map[string]any
				require.NoError(t, json.Unmarshal([]byte(local), &got), "stdout must be one JSON document: %s", local)
				assert.Equal(t, false, got["verified"])
				assert.Equal(t, false, got["integrity_check"])
				assert.Contains(t, got["unfinished"], "malformed")
			}
		})
	}
}

// TestRouteVerify_Request_HasMethodPathHeaderAndID verifies what the routed
// command sends: the route that the server has, and the node id.
func TestRouteVerify_Request_HasMethodPathHeaderAndID(t *testing.T) {
	for _, tc := range []struct{ name, id, wantBody, answer string }{
		{"board", "", `{}`,
			`{"status":"ok","verified":true,"integrity_check":true,"total_nodes":0,"mismatches":[],"no_hash":[],"uid_unique_ok":true}`},
		{"one node", "TEST-7.1", `{"id":"TEST-7.1"}`,
			`{"id":"TEST-7.1","status":"ok","verified":true,"total_nodes":1,"mismatches":[],"no_hash":[],"content_hash":"h","uid_unique_ok":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saveAndResetApp(t)
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/api/v1/admin/verify", r.URL.Path)
				assert.Equal(t, "mtix", r.Header.Get("X-Requested-With"))
				assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.JSONEq(t, tc.wantBody, string(body))
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.answer)
			}))
			defer srv.Close()
			_, exit := verifyOutput(t, false, func() error { return routeToServer(newVerifyCmd(), verifyArgs(tc.id), serverPort(t, srv)) })
			assert.Equal(t, 0, exit)
			assert.Equal(t, 1, calls)
		})
	}
}

// TestRouteVerify_NoUsableAnswer_IsExit1AndPrintsNothing verifies that an
// answer that proves nothing is never passed on as a report.
func TestRouteVerify_NoUsableAnswer_IsExit1AndPrintsNothing(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		code     int
		body     string
		want     string
	}{
		{"older server for the board", "", 200, `{"status":"ok","integrity_check":true,"uid_unique_ok":true}`, "older version"},
		{"older server for one node", "TEST-1", 200, `{"status":"ok","integrity_check":true,"uid_unique_ok":true}`, "older version"},
		{"the id was ignored", "TEST-1", 200, `{"status":"ok","verified":true,"mismatches":[],"no_hash":[],"uid_unique_ok":true}`, "older version"},
		{"not found", "TEST-9", 404, `{"error":{"code":"NOT_FOUND","message":"node TEST-9: not found"}}`, "server error: node TEST-9: not found"},
		{"no JSON error", "", 502, `bad gateway`, "server returned 502: bad gateway"},
		{"no JSON report", "", 200, `<html>`, "cannot be used, so it proves nothing"},
		{"two empty lists alone", "", 200, `{"mismatches":[],"no_hash":[]}`, "incomplete or contradicts itself"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saveAndResetApp(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			var err error
			out := captureStdout(t, func() { err = routeToServer(newVerifyCmd(), verifyArgs(tc.id), serverPort(t, srv)) })
			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, 1, exitCodeForError(err))
			assert.Empty(t, out)
		})
	}
}

// verifyAnswer is the whole answer that a server gives for one node, or for the
// board (empty id), in one state. The tests below pass it on, or change it.
func verifyAnswer(id, state string) map[string]any {
	node := id
	answer := map[string]any{"status": "ok", "verified": true, "total_nodes": 1,
		"mismatches": []string{}, "no_hash": []string{}, "uid_unique_ok": true}
	if id == "" {
		node = "TEST-2"
		answer["integrity_check"], answer["total_nodes"] = true, 3
	} else {
		answer["id"], answer["content_hash"] = id, "h"
	}
	if state == "good" {
		return answer
	}
	answer["verified"], answer["status"] = false, "mismatch"
	switch state {
	case "mismatch":
		answer["mismatches"] = []string{node}
	case "missing":
		answer["status"], answer["no_hash"] = "not_checked", []string{node}
		if id != "" {
			answer["content_hash"] = ""
		}
	case "shared":
		answer["uid_unique_ok"], answer["uid_unique_recovery"] = false, "nodes share a uid"
	case "damaged":
		answer["status"], answer["integrity_check"] = "bad page", false
	case "unfinished":
		answer["status"], answer["integrity_check"] = "malformed", false
		answer["uid_unique_ok"], answer["unfinished"] = false, "malformed"
		answer["total_nodes"] = 0
		delete(answer, "content_hash")
	}
	return answer
}

// verifyAnswers are the states a server can answer with, and what the routed
// command makes of each.
var verifyAnswers = []struct {
	name, id, state string
	exit            int
	text            string
}{
	{"board good", "", "good", 0, "All content hashes verified OK"},
	{"board mismatch", "", "mismatch", 2, "INTEGRITY FAILURE: 1 nodes"},
	{"board missing", "", "missing", 2, "NOT CHECKED: 1 nodes"},
	{"board shared", "", "shared", 2, "INTEGRITY FAILURE: nodes share a uid"},
	{"board damaged", "", "damaged", 4, "the database is damaged: bad page"},
	{"board unfinished", "", "unfinished", 4, "NOT FINISHED"},
	{"node good", "TEST-1", "good", 0, "All content hashes verified OK"},
	{"node mismatch", "TEST-1", "mismatch", 2, "INTEGRITY FAILURE: 1 nodes"},
	{"node missing", "TEST-1", "missing", 2, "NOT CHECKED: 1 nodes"},
	{"node shared", "TEST-1", "shared", 2, "INTEGRITY FAILURE: nodes share a uid"},
	{"node unfinished", "TEST-1", "unfinished", 4, "NOT FINISHED"},
}

// routeAnswer runs the routed command against a server that gives this answer
// with HTTP 200, and returns what it printed and its error.
func routeAnswer(t *testing.T, id string, answer map[string]any) (string, error) {
	t.Helper()
	body, err := json.Marshal(answer)
	require.NoError(t, err)
	return routeRawAnswer(t, id, string(body))
}

// routeRawAnswer is routeAnswer for JSON text that no map can hold.
func routeRawAnswer(t *testing.T, id, body string) (string, error) {
	t.Helper()
	saveAndResetApp(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
	defer srv.Close()
	port := serverPort(t, srv)
	var err error
	out := captureStdout(t, func() { err = routeToServer(newVerifyCmd(), verifyArgs(id), port) })
	return out, err
}

// TestRouteVerify_WholeAnswer_IsPassedOn is the control of the two tests after
// it: each answer they change is accepted as it is, a failure report too.
func TestRouteVerify_WholeAnswer_IsPassedOn(t *testing.T) {
	for _, tc := range verifyAnswers {
		t.Run(tc.name, func(t *testing.T) {
			out, err := routeAnswer(t, tc.id, verifyAnswer(tc.id, tc.state))
			assert.Equal(t, tc.exit, exitCodeForError(err))
			assert.Contains(t, out, tc.text)
		})
	}
}

// TestRouteVerify_AnswerWithoutAField_IsExit1AndPrintsNothing verifies that a
// 200 that lacks any one field of its report is refused before anything is
// printed, whatever the report says (MTIX-368).
func TestRouteVerify_AnswerWithoutAField_IsExit1AndPrintsNothing(t *testing.T) {
	older := map[string]bool{"id": true, "mismatches": true, "no_hash": true} // what an older server leaves out
	for _, tc := range verifyAnswers {
		for field := range verifyAnswer(tc.id, tc.state) {
			t.Run(tc.name+" without "+field, func(t *testing.T) {
				answer := verifyAnswer(tc.id, tc.state)
				delete(answer, field)
				want := "incomplete or contradicts itself"
				if older[field] {
					want = "older version"
				}
				out, err := routeAnswer(t, tc.id, answer)
				assert.ErrorContains(t, err, want)
				assert.Equal(t, 1, exitCodeForError(err))
				assert.Empty(t, out)
			})
		}
	}
}

// TestRouteVerify_AnswerThatContradictsItself_IsExit1AndPrintsNothing verifies
// that a 200 with one field that does not fit the others is refused before
// anything is printed, for a good verdict and for a bad one (MTIX-368).
func TestRouteVerify_AnswerThatContradictsItself_IsExit1AndPrintsNothing(t *testing.T) {
	const board, node = "", "TEST-1"
	none, other, twice := []string{}, []string{"TEST-2"}, []string{"TEST-2", "TEST-2"}
	for _, tc := range []struct {
		name, id, state, field string
		value                  any
	}{
		{"board good but a mismatch", board, "good", "mismatches", other},
		{"board good but a missing hash", board, "good", "no_hash", other},
		{"board good but a negative count", board, "good", "total_nodes", -1},
		{"board good but status mismatch", board, "good", "status", "mismatch"},
		{"board good but not verified", board, "good", "verified", false},
		{"board good but uids not unique", board, "good", "uid_unique_ok", false},
		{"board good but a shared uid", board, "good", "uid_unique_recovery", "nodes share a uid"},
		{"board good but not finished", board, "good", "unfinished", "malformed"},
		{"board good but damaged", board, "good", "integrity_check", false},
		{"board good but the hash of a node", board, "good", "content_hash", "h"},
		{"board mismatch but none listed", board, "mismatch", "mismatches", none},
		{"board mismatch but no id", board, "mismatch", "mismatches", []string{""}},
		{"board mismatch but fewer nodes counted", board, "mismatch", "total_nodes", 0},
		{"board mismatch but status ok", board, "mismatch", "status", "ok"},
		{"board mismatch but status not_checked", board, "mismatch", "status", "not_checked"},
		{"board mismatch but status of a damaged database", board, "mismatch", "status", "bad page"},
		{"board mismatch but verified", board, "mismatch", "verified", true},
		{"board mismatch but damaged", board, "mismatch", "integrity_check", false},
		{"board mismatch but one node twice", board, "mismatch", "mismatches", twice},
		{"board mismatch but the node in both lists", board, "mismatch", "no_hash", other},
		{"board missing but one node twice", board, "missing", "no_hash", twice},
		{"board missing but none listed", board, "missing", "no_hash", none},
		{"board missing but status mismatch", board, "missing", "status", "mismatch"},
		{"board shared but uids unique", board, "shared", "uid_unique_ok", true},
		{"board shared but status not_checked", board, "shared", "status", "not_checked"},
		{"board damaged but status ok", board, "damaged", "status", "ok"},
		{"board damaged but status mismatch", board, "damaged", "status", "mismatch"},
		{"board damaged but status not_checked", board, "damaged", "status", "not_checked"},
		{"board damaged but verified", board, "damaged", "verified", true},
		{"board damaged but integrity_check true", board, "damaged", "integrity_check", true},
		{"board unfinished but uids unique", board, "unfinished", "uid_unique_ok", true},
		{"board unfinished but uids read", board, "unfinished", "uid_unique_recovery", "nodes share a uid"},
		{"node good but an empty hash", node, "good", "content_hash", ""},
		{"node good but not counted", node, "good", "total_nodes", 0},
		{"node good but two counted", node, "good", "total_nodes", 2},
		{"node good but integrity_check", node, "good", "integrity_check", true},
		{"node mismatch but another node listed", node, "mismatch", "mismatches", other},
		{"node mismatch but a missing hash too", node, "mismatch", "no_hash", []string{node}},
		{"node missing but a stored hash", node, "missing", "content_hash", "h"},
		{"node unfinished but a stored hash", node, "unfinished", "content_hash", "h"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := verifyAnswer(tc.id, tc.state)
			answer[tc.field] = tc.value
			out, err := routeAnswer(t, tc.id, answer)
			assert.ErrorContains(t, err, "incomplete or contradicts itself")
			assert.Equal(t, 1, exitCodeForError(err))
			assert.Empty(t, out)
		})
	}
}

// TestRouteVerify_DamageReportWithANodeTwice_IsPassedOn verifies that the lists
// refused above for a sound board are accepted in a report of damage: a damaged
// index can give a row twice, and the command must still end with exit 4.
func TestRouteVerify_DamageReportWithANodeTwice_IsPassedOn(t *testing.T) {
	none, once, twice := []string{}, []string{"TEST-2"}, []string{"TEST-2", "TEST-2"}
	for _, tc := range []struct {
		name               string
		mismatches, noHash []string
	}{
		{"twice as a mismatch", twice, none},
		{"twice without a hash", none, twice},
		{"once in each list", once, once},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := verifyAnswer("", "damaged")
			answer["mismatches"], answer["no_hash"] = tc.mismatches, tc.noHash
			out, err := routeAnswer(t, "", answer)
			assert.Equal(t, 4, exitCodeForError(err))
			assert.Contains(t, out, "the database is damaged: bad page")
		})
	}
}

// verifyRawGood are the texts between the braces of a good report, for the board
// and for one node, that the tests below add a field to or change.
var verifyRawGood = map[string]string{
	"": `"status":"ok","verified":true,"integrity_check":true,"total_nodes":1,"mismatches":[],"no_hash":[],"uid_unique_ok":true`,
	"TEST-1": `"id":"TEST-1","status":"ok","verified":true,"total_nodes":1,"mismatches":[],"no_hash":[],` +
		`"content_hash":"h","uid_unique_ok":true`,
}

// assertRefusedAnswer verifies exit 1 with nothing printed for one 200.
func assertRefusedAnswer(t *testing.T, id, body string) {
	t.Helper()
	out, err := routeRawAnswer(t, id, body)
	assert.ErrorContains(t, err, "it proves nothing", body)
	assert.Equal(t, 1, exitCodeForError(err), body)
	assert.Empty(t, out, body)
}

// TestRouteVerify_RepeatedField_IsExit1AndPrintsNothing verifies that a 200 with
// a field twice is refused, whichever of the two comes last: the decoder keeps
// only the last one, so a finding could be lost. Letter case and escapes do not
// make another field, and the rule holds below the outer object too (MTIX-368).
func TestRouteVerify_RepeatedField_IsExit1AndPrintsNothing(t *testing.T) {
	for id, good := range verifyRawGood {
		for _, field := range []string{`"id":"TEST-2"`, `"status":"mismatch"`, `"verified":false`, `"integrity_check":false`,
			`"total_nodes":2`, `"mismatches":["TEST-1"]`, `"no_hash":["TEST-1"]`, `"content_hash":"x"`, `"uid_unique_ok":false`,
			`"MISMATCHES":["TEST-1"]`, `"\u006dismatches":["TEST-1"]`, `"mi\u017fmatches":["TEST-1"]`} {
			name, _, _ := strings.Cut(field, ":")
			if name == `"id"` || name == `"content_hash"` || name == `"integrity_check"` {
				if !strings.Contains(good, name) {
					continue // not a field of this report
				}
			}
			t.Run("id="+id+" "+field, func(t *testing.T) {
				assertRefusedAnswer(t, id, "{"+field+","+good+"}")
				assertRefusedAnswer(t, id, "{"+good+","+field+"}")
			})
		}
		for _, field := range []string{`"new":{"a":1,"a":2}`, `"new":[{"a":1,"A":2}]`, `"new":1,"new":1`} {
			t.Run("id="+id+" "+field, func(t *testing.T) { assertRefusedAnswer(t, id, "{"+good+","+field+"}") })
		}
	}
}

// TestRouteVerify_NullField_IsExit1AndPrintsNothing verifies that a 200 with
// a field that is null is refused, also a field that may be absent or that this
// version does not know, and so is a list with a null in it.
func TestRouteVerify_NullField_IsExit1AndPrintsNothing(t *testing.T) {
	for id, good := range verifyRawGood {
		for _, field := range []string{"id", "status", "verified", "integrity_check", "total_nodes", "mismatches", "no_hash",
			"content_hash", "uid_unique_ok", "uid_unique_recovery", "unfinished", "new"} {
			t.Run("id="+id+" "+field, func(t *testing.T) {
				var answer map[string]any
				require.NoError(t, json.Unmarshal([]byte("{"+good+"}"), &answer))
				answer[field] = nil
				body, err := json.Marshal(answer)
				require.NoError(t, err)
				assertRefusedAnswer(t, id, string(body))
			})
		}
		for _, list := range []string{"mismatches", "no_hash"} {
			t.Run("id="+id+" null in "+list, func(t *testing.T) {
				assertRefusedAnswer(t, id, "{"+strings.Replace(good, `"`+list+`":[]`, `"`+list+`":[null]`, 1)+"}")
			})
		}
	}
}

// TestRouteVerify_UnknownField_IsPassedOn is the control of the two tests above:
// their reports are good without the change, and a field that a newer server
// adds does no harm.
func TestRouteVerify_UnknownField_IsPassedOn(t *testing.T) {
	for id, good := range verifyRawGood {
		for _, more := range []string{``, `,"new":{"a":1,"b":[{"a":null}]}`} {
			t.Run("id="+id+" "+more, func(t *testing.T) {
				out, err := routeRawAnswer(t, id, "{"+good+more+"}")
				require.NoError(t, err)
				assert.Contains(t, out, "All content hashes verified OK")
			})
		}
	}
}

// TestVerifyCmd_AfterRouting_DoesNotRunAgain verifies that the local body is
// skipped when the server has answered: there is no local store then.
func TestVerifyCmd_AfterRouting_DoesNotRunAgain(t *testing.T) {
	saveAndResetApp(t)
	cmd := newVerifyCmd()
	cmd.SetContext(withRouted(context.Background()))
	require.NoError(t, cmd.RunE(cmd, nil))
	cmd.SetContext(context.Background())
	require.ErrorContains(t, cmd.RunE(cmd, nil), "not in an mtix project")
}
