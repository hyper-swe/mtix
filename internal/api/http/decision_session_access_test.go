// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package http

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type testWebPair struct {
	cookie *http.Cookie
	secret string
}

func webPair(t *testing.T, s *Server) testWebPair {
	t.Helper()
	token := testLink(t, s, s.clock())
	c, v := issuedPair(t, exchangeResponse(s, exchangeRequest(token)))
	return testWebPair{c, v}
}

func (p testWebPair) request(path string, post bool) *http.Request {
	method := http.MethodGet
	if post {
		method = http.MethodPost
	}
	r := httptest.NewRequest(method, ownOrigin+decisionListPath+path, strings.NewReader(`{"option":"yes","request_key":"web-one"}`))
	r.RemoteAddr = "127.0.0.1:3001"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Requested-With", "mtix")
	r.Header.Set("Origin", ownOrigin)
	if p.cookie != nil {
		r.AddCookie(p.cookie)
	}
	if p.secret != "" {
		r.Header.Set("X-Mtix-Session", p.secret)
	}
	return r
}

func requireWebRefused(t *testing.T, s *Server, r *http.Request) {
	t.Helper()
	w := exchangeResponse(s, r)
	require.Equal(t, 401, w.Code)
	require.Equal(t, "SESSION_REQUIRED", errCode(t, w))
	require.True(t, len(w.Header().Values("Set-Cookie")) == 0)
}

func TestDecisionWebPairMatrix(t *testing.T) {
	s, id := exchangeFixture(t, testSessionFiles(t))
	a, b := webPair(t, s), webPair(t, s)
	for _, verb := range []string{"answers", "ack-closed", "ack-attention", "set-aside"} {
		path := "/" + id + "/" + verb
		for _, pair := range []testWebPair{{}, {cookie: a.cookie}, {secret: a.secret}, {a.cookie, b.secret}} {
			requireWebRefused(t, s, pair.request(path, true))
		}
		for _, key := range []string{"Cookie", "X-Mtix-Session", "X-Mtix-Frontend-Token"} {
			r := a.request(path, true)
			r.Header.Add(key, "other")
			if key == "Cookie" {
				r.AddCookie(a.cookie)
			}
			requireWebRefused(t, s, r)
		}
		r := a.request(path, true)
		r.Header.Del("Origin")
		require.Equal(t, 403, exchangeResponse(s, r).Code)
	}
	before := exchangeResponse(s, a.request("/"+id, false))
	require.Empty(t, decodeMap(t, before)["answers"])
	require.Equal(t, 200, exchangeResponse(s, a.request("/"+id+"/set-aside", true)).Code)
	r := a.request("/"+id+"/answers", true)
	r.Header.Set("X-Agent-ID", "other")
	w := exchangeResponse(s, r)
	require.Equal(t, 201, w.Code)
	require.True(t, len(w.Header().Values("Set-Cookie")) == 0)
	require.Contains(t, decodeMap(t, w)["view_flags"], "set_aside")
	require.True(t, strings.Contains(w.Body.String(), `"channel":"web"`))
	require.True(t, strings.Contains(w.Body.String(), `"author":"founder"`))
}

func TestDecisionWebRevocation(t *testing.T) {
	store := testSessionFiles(t)
	first, id := exchangeFixture(t, store)
	other, err := NewDecisionSessions(store.board)
	require.NoError(t, err)
	second, otherID := exchangeFixture(t, other)
	a, b := webPair(t, first), webPair(t, second)
	requireWebRefused(t, second, a.request("/"+otherID+"/answers", true))
	w := exchangeResponse(first, a.request("", false))
	require.NotNil(t, decodeMap(t, w)["viewer"])
	tag := w.Header().Get("ETag")
	require.NotEmpty(t, tag)
	guest := testWebPair{cookie: a.cookie}
	require.Nil(t, decodeMap(t, exchangeResponse(first, guest.request("", false)))["viewer"])
	moved := filepath.Join(t.TempDir(), "moved")
	require.NoError(t, os.Rename(store.board, moved))
	peer, err := NewDecisionSessions(moved)
	require.NoError(t, err)
	require.NoError(t, peer.Revoke())
	require.NoError(t, os.Rename(moved, store.board))
	r := a.request("", false)
	r.Header.Set("If-None-Match", tag)
	after := exchangeResponse(first, r)
	require.Equal(t, 200, after.Code)
	require.Nil(t, decodeMap(t, after)["viewer"])
	requireWebRefused(t, first, a.request("/"+id+"/answers", true))
	requireWebRefused(t, second, b.request("/"+otherID+"/answers", true))
	require.Empty(t, decodeMap(t, exchangeResponse(first, a.request("/"+id, false)))["answers"])
}

func TestDecisionWebExpiryAndDetach(t *testing.T) {
	for _, fault := range []string{"expiry", "rollback", "detach", "witness"} {
		store := testSessionFiles(t)
		s, id := exchangeFixture(t, store)
		pair := webPair(t, s)
		s.clock = func() time.Time { return fixedNow().Add(12*time.Hour - time.Second) }
		require.NotNil(t, decodeMap(t, exchangeResponse(s, pair.request("", false)))["viewer"])
		switch fault {
		case "expiry":
			s.clock = func() time.Time { return fixedNow().Add(12 * time.Hour) }
		case "rollback":
			s.clock = fixedNow
		case "detach":
			moved := filepath.Join(t.TempDir(), "moved")
			require.NoError(t, os.Rename(store.board, moved))
			requireWebRefused(t, s, pair.request("/"+id+"/answers", true))
			require.NoError(t, os.Rename(moved, store.board))
		case "witness":
			require.NoError(t, os.WriteFile(filepath.Join(store.dir, store.key+".epoch"), []byte("bad"), 0600))
		}
		requireWebRefused(t, s, pair.request("/"+id+"/answers", true))
		require.Nil(t, decodeMap(t, exchangeResponse(s, pair.request("", false)))["viewer"])
	}
}

type sessionCommitRecorder struct {
	*httptest.ResponseRecorder
	check func()
}

func (r *sessionCommitRecorder) WriteHeader(status int) {
	r.check()
	r.ResponseRecorder.WriteHeader(status)
}

func TestDecisionWebPortIsolation(t *testing.T) {
	store := testSessionFiles(t)
	s, id := exchangeFixture(t, store)
	pair := webPair(t, s)
	peer, err := NewDecisionSessions(store.board)
	require.NoError(t, err)
	other, stop := startExchangeAddress(t, peer, "")
	defer stop()
	r := pair.request("/"+id+"/answers", true)
	r.Host = "127.0.0.1:" + other.config.Port
	r.Header.Set("Origin", "http://"+r.Host)
	r.AddCookie(&http.Cookie{Name: "mtix_dsess_" + other.config.Port, Value: pair.cookie.Value})
	requireWebRefused(t, other, r)
	r = pair.request("/"+id+"/answers", true)
	r.AddCookie(&http.Cookie{Name: "mtix_dsess_" + other.config.Port, Value: "unrelated"})
	require.Equal(t, 201, exchangeResponse(s, r).Code)
}
