// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package http

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func exchangeFixture(t *testing.T, store *DecisionSessions) (*Server, string) {
	t.Helper()
	api, id := answerFixture(t)
	s := newDecisionServer(t, "127.0.0.1", api.DecisionService)
	t.Cleanup(s.wsHub.Close)
	stop, err := s.PublishDecisionInstance(store)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, stop()) })
	return s, id
}

func testLink(t *testing.T, s *Server, issued time.Time) string {
	t.Helper()
	i := s.decisionInstance
	token, err := i.store.mintLink(i.record, "founder", issued)
	require.NoError(t, err)
	require.True(t, sessionValueOK(token))
	return token
}

func exchangeRequest(token string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, ownOrigin+"/api/v1/decisions/session", strings.NewReader(`{"token":"`+token+`"}`))
	req.RemoteAddr = "127.0.0.1:3000"
	req.Header.Set("Origin", ownOrigin)
	req.Header.Set("X-Requested-With", "mtix")
	req.Header.Set("Content-Type", "application/json")
	return req
}

func exchangeResponse(s *Server, req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, req)
	return w
}

func rejectedExchange(t *testing.T, w *httptest.ResponseRecorder, token string) {
	t.Helper()
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Equal(t, "TOKEN_INVALID", errCode(t, w))
	noExchangeCredentials(t, w, token)
}

func noExchangeCredentials(t *testing.T, w *httptest.ResponseRecorder, token string) {
	t.Helper()
	require.True(t, len(w.Header().Values("Set-Cookie")) == 0)
	require.False(t, strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), token))
	require.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))
}

func issuedPair(t *testing.T, w *httptest.ResponseRecorder) (*http.Cookie, string) {
	t.Helper()
	require.Equal(t, 200, w.Code)
	require.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))
	require.Contains(t, w.Header().Get("Cache-Control"), "no-store")
	cookies := w.Result().Cookies()
	require.Equal(t, 1, len(cookies))
	c := cookies[0]
	require.Equal(t, "mtix_dsess_"+decTestPort, c.Name)
	require.Equal(t, "/api/v1/decisions", c.Path)
	require.Equal(t, 43200, c.MaxAge)
	require.Equal(t, http.SameSiteStrictMode, c.SameSite)
	require.True(t, c.HttpOnly)
	id, epoch, ok := strings.Cut(c.Value, ".")
	require.True(t, epoch != "")
	require.True(t, ok && sessionValueOK(id))
	var data map[string]string
	require.True(t, json.Unmarshal(w.Body.Bytes(), &data) == nil && len(data) == 1)
	require.True(t, sessionValueOK(data["secret"]) && data["secret"] != id)
	return c, data["secret"]
}

func TestDecisionExchangeRace(t *testing.T) {
	store := testSessionFiles(t)
	s, _ := exchangeFixture(t, store)
	token := testLink(t, s, fixedNow())
	raw, err := os.ReadFile(filepath.Join(store.dir, store.key+".json"))
	require.NoError(t, err)
	require.False(t, strings.Contains(string(raw), token))
	require.True(t, strings.Contains(string(raw), sessionHash(token)))
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { <-start; results <- exchangeResponse(s, exchangeRequest(token)) }()
	}
	close(start)
	a, b := <-results, <-results
	if b.Code == 200 {
		a, b = b, a
	}
	issuedPair(t, a)
	rejectedExchange(t, b, token)
	require.Equal(t, 401, b.Code)
	marker := filepath.Join(store.dir, store.key+".consumed", sessionHash(token))
	info, err := os.Lstat(marker)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode())
}

func TestDecisionExchangeGuards(t *testing.T) {
	s, _ := exchangeFixture(t, testSessionFiles(t))
	token := testLink(t, s, fixedNow())
	for n, alter := range []func(*http.Request){
		func(r *http.Request) { r.Header.Del("Origin") },
		func(r *http.Request) { r.Header.Add("Origin", ownOrigin) },
		func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:1") },
		func(r *http.Request) { r.Host = "127.0.0.1:1" },
		func(r *http.Request) { r.Header.Del("X-Requested-With") },
		func(r *http.Request) { r.Header.Add("X-Requested-With", "mtix") },
		func(r *http.Request) { r.Header.Set("X-Mtix-Frontend-Token", "other") },
		func(r *http.Request) { r.RemoteAddr = "192.0.2.1:1"; r.Header.Set("X-Forwarded-For", "127.0.0.1") },
		func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
	} {
		req := exchangeRequest(token)
		alter(req)
		w := exchangeResponse(s, req)
		want := []string{"ORIGIN_MISMATCH", "ORIGIN_MISMATCH", "ORIGIN_MISMATCH", "ORIGIN_MISMATCH", "CSRF_VIOLATION", "TOKEN_INVALID", "TOKEN_INVALID", "NOT_LOOPBACK", "TOKEN_INVALID"}[n]
		status := 403
		if want == "TOKEN_INVALID" {
			status = 401
		}
		require.Equal(t, status, w.Code)
		require.Equal(t, want, errCode(t, w))
		noExchangeCredentials(t, w, token)
	}
	issuedPair(t, exchangeResponse(s, exchangeRequest(token)))
}

func TestDecisionExchangeSingleField(t *testing.T) {
	s, _ := exchangeFixture(t, testSessionFiles(t))
	token := testLink(t, s, fixedNow())
	for _, extra := range []string{`,"token":"` + token + `"}`, `,"owner":"other"}`, `}{}`, `}` + strings.Repeat(" ", 2048)} {
		req := exchangeRequest(token)
		req.Body = httptest.NewRequest("POST", "/", strings.NewReader(`{"token":"`+token+`"`+extra)).Body
		rejectedExchange(t, exchangeResponse(s, req), token)
	}
	issuedPair(t, exchangeResponse(s, exchangeRequest(token)))
}

func TestDecisionExchangeTimes(t *testing.T) {
	for _, age := range []time.Duration{-1, 5*time.Minute - 1, 5 * time.Minute, 6 * time.Minute} {
		s, _ := exchangeFixture(t, testSessionFiles(t))
		token := testLink(t, s, fixedNow().Add(-age))
		w := exchangeResponse(s, exchangeRequest(token))
		if age > 0 && age < 5*time.Minute {
			issuedPair(t, w)
			continue
		}
		noExchangeCredentials(t, w, token)
		require.Equal(t, 401, w.Code)
		require.Equal(t, "TOKEN_EXPIRED", errCode(t, w))
	}
}

func TestDecisionExchangeRestartAndRevoke(t *testing.T) {
	store := testSessionFiles(t)
	s, _ := exchangeFixture(t, store)
	token := testLink(t, s, fixedNow())
	peer, err := NewDecisionSessions(store.board)
	require.NoError(t, err)
	next, _ := exchangeFixture(t, peer)
	require.True(t, s.decisionInstance.record.ID != next.decisionInstance.record.ID)
	rejectedExchange(t, exchangeResponse(next, exchangeRequest(token)), token)
	newer := testLink(t, next, fixedNow())
	rejectedExchange(t, exchangeResponse(s, exchangeRequest(token)), token)
	require.NoError(t, store.Revoke())
	rejectedExchange(t, exchangeResponse(next, exchangeRequest(newer)), newer)
	valid := testLink(t, next, fixedNow())
	issuedPair(t, exchangeResponse(next, exchangeRequest(valid)))
}

func TestDecisionExchangeFiles(t *testing.T) {
	for _, fault := range []string{"marker", "mode", "missing", "mismatch", "rollback", "replacement"} {
		store := testSessionFiles(t)
		s, _ := exchangeFixture(t, store)
		token := testLink(t, s, fixedNow())
		state := filepath.Join(store.dir, store.key+".json")
		witness := filepath.Join(store.dir, store.key+".epoch")
		markerDir := filepath.Join(store.dir, store.key+".consumed")
		switch fault {
		case "marker":
			require.NoError(t, os.Mkdir(markerDir, 0700))
			require.NoError(t, os.WriteFile(filepath.Join(markerDir, sessionHash(token)), nil, 0600))
		case "mode":
			require.NoError(t, os.Chmod(state, 0644))
		case "missing":
			require.NoError(t, os.Rename(witness, witness+".old"))
		case "mismatch":
			require.NoError(t, os.WriteFile(witness, []byte("bad"), 0600))
		case "rollback":
			raw, err := os.ReadFile(state)
			require.NoError(t, err)
			stamp, err := os.ReadFile(witness)
			require.NoError(t, err)
			require.NoError(t, store.Revoke())
			require.NoError(t, os.WriteFile(state, raw, 0600))
			require.NoError(t, os.WriteFile(witness, stamp, 0600))
		case "replacement":
			require.NoError(t, os.Rename(store.board, filepath.Join(t.TempDir(), "old")))
			require.NoError(t, os.Mkdir(store.board, 0700))
		}
		rejectedExchange(t, exchangeResponse(s, exchangeRequest(token)), token)
		if fault != "marker" {
			require.NoDirExists(t, markerDir)
		}
	}
}

func TestDecisionExchangeInterrupted(t *testing.T) {
	store := testSessionFiles(t)
	s, _ := exchangeFixture(t, store)
	token := testLink(t, s, fixedNow())
	store.beforePublish = func(stage string) error {
		if stage == "issue" {
			return errSessionStore
		}
		return nil
	}
	rejectedExchange(t, exchangeResponse(s, exchangeRequest(token)), token)
	store.beforePublish = nil
	require.FileExists(t, filepath.Join(store.dir, store.key+".consumed", sessionHash(token)))
	rejectedExchange(t, exchangeResponse(s, exchangeRequest(token)), token)
	require.Zero(t, len(s.decisionInstance.sessions))
}

func TestDecisionExchangeLogging(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s := NewServer(Services{}, logger, ServerConfig{Bind: "127.0.0.1", Port: decTestPort}, fixedNow)
	t.Cleanup(s.wsHub.Close)
	api, _ := answerFixture(t)
	s.SetDecisionAPI(api.DecisionService, DecisionRESTConfig{})
	stop, err := s.PublishDecisionInstance(testSessionFiles(t))
	require.NoError(t, err)
	defer func() { require.NoError(t, stop()) }()
	token := testLink(t, s, fixedNow())
	w := exchangeResponse(s, exchangeRequest(token))
	cookie, secret := issuedPair(t, w)
	loser := exchangeResponse(s, exchangeRequest(token))
	rejectedExchange(t, loser, token)
	require.Positive(t, logs.Len())
	for _, v := range []string{cookie.Value, secret, token} {
		require.False(t, strings.Contains(logs.String(), v))
		require.False(t, strings.Contains(loser.Body.String(), v))
	}
	require.False(t, strings.Contains(w.Body.String(), token))
}

func TestDecisionExchangeReturnedDirectory(t *testing.T) {
	store := testSessionFiles(t)
	s, _ := exchangeFixture(t, store)
	token := testLink(t, s, fixedNow())
	moved := filepath.Join(t.TempDir(), "moved")
	require.NoError(t, os.Rename(store.board, moved))
	peer, err := NewDecisionSessions(moved)
	require.NoError(t, err)
	require.NoError(t, peer.Revoke())
	require.NoError(t, os.Rename(moved, store.board))
	rejectedExchange(t, exchangeResponse(s, exchangeRequest(token)), token)
	require.Zero(t, len(s.decisionInstance.sessions))
}
