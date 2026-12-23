// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package http

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func sessionServer(t *testing.T, store *DecisionSessions) (*Server, *httptest.Server) {
	t.Helper()
	s := newDecisionServer(t, "127.0.0.1", &stubDecisionAPI{view: fixtureView()})
	ts := httptest.NewUnstartedServer(s.Router())
	u, err := url.Parse("http://" + ts.Listener.Addr().String())
	require.NoError(t, err)
	s.config.Port = u.Port()
	closeRecord, err := s.publishDecisionInstance(store, ts.Listener.Addr())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, closeRecord()) })
	ts.Start()
	t.Cleanup(ts.Close)
	t.Cleanup(s.wsHub.Close)
	return s, ts
}

func TestDecisionInstanceProof(t *testing.T) {
	store := testSessionFiles(t)
	one, ts := sessionServer(t, store)
	peer, err := NewDecisionSessions(store.board)
	require.NoError(t, err)
	two, _ := sessionServer(t, peer)
	live, stale, err := store.Discover(t.Context())
	require.NoError(t, err)
	require.Empty(t, stale)
	require.Equal(t, 2, len(live))
	require.NotEqual(t, one.config.Port, two.config.Port)
	other := testSessionFiles(t)
	require.NotEqual(t, store.key, other.key)
	instance := one.decisionInstance.record
	require.True(t, instance.live(t.Context()))
	for _, alter := range []func(*instanceRecord){
		func(r *instanceRecord) { r.Board = other.key },
		func(r *instanceRecord) { r.ID = randomSessionValue() },
		func(r *instanceRecord) { r.Key = randomSessionValue() },
		func(r *instanceRecord) { r.Port = two.config.Port },
	} {
		copy := instance
		alter(&copy)
		require.False(t, copy.live(t.Context()))
	}
	ts.Close()
	live, stale, err = peer.Discover(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, len(live))
	require.Equal(t, []string{one.config.Port}, stale)
}

func TestDecisionInstanceProofScope(t *testing.T) {
	store := testSessionFiles(t)
	s := newDecisionServer(t, "127.0.0.1", &stubDecisionAPI{})
	stop, err := s.PublishDecisionInstance(store)
	require.NoError(t, err)
	defer func() { require.NoError(t, stop()) }()
	path := "/api/v1/decisions/session/proof"
	for _, peer := range []string{"192.0.2.1:1000", "127.0.0.1:1000"} {
		req := httptest.NewRequest(http.MethodPost, ownOrigin+path, nil)
		req = localProofRequest(t, req)
		req.RemoteAddr = peer
		req.Header.Set("X-Requested-With", "mtix")
		req.Header.Set("X-Mtix-Nonce", randomSessionValue())
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, req)
		if peer == "127.0.0.1:1000" {
			require.Equal(t, http.StatusOK, w.Code)
		} else {
			require.NotEqual(t, http.StatusOK, w.Code)
		}
		require.False(t, strings.Contains(w.Body.String(), s.decisionInstance.record.Key))
	}
	info, err := os.Stat(store.dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

func TestDecisionInstanceCleanStop(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		store := testSessionFiles(t)
		s := newDecisionServer(t, "127.0.0.1", nil)
		stop, err := s.PublishDecisionInstance(store)
		require.NoError(t, err)
		path := filepath.Join(store.dir, s.decisionInstance.record.name())
		require.FileExists(t, path)
		if interrupted {
			require.NoError(t, os.WriteFile(filepath.Join(store.dir, store.key+".epoch"), []byte("incomplete"), 0600))
			_, _, err = store.Discover(t.Context())
			require.Error(t, err)
		}
		require.NoError(t, stop())
		_, err = os.Lstat(path)
		require.ErrorIs(t, err, os.ErrNotExist)
		s.wsHub.Close()
	}
}

func TestDecisionInstanceLimitAndOutput(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s := NewServer(Services{}, logger, ServerConfig{Bind: "127.0.0.1", Port: decTestPort}, fixedNow)
	t.Cleanup(s.wsHub.Close)
	stop, err := s.PublishDecisionInstance(testSessionFiles(t))
	require.NoError(t, err)
	defer func() { require.NoError(t, stop()) }()
	canary := strings.Repeat("A", 43)
	s.decisionInstance.record.Key = canary
	for n := 0; n < 13; n++ {
		req := httptest.NewRequest(http.MethodPost, ownOrigin+"/api/v1/decisions/session/proof", nil)
		req = localProofRequest(t, req)
		req.RemoteAddr = "127.0.0.1:1000"
		req.Header.Set("X-Requested-With", "mtix")
		req.Header.Set("X-Mtix-Nonce", randomSessionValue())
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, req)
		want := http.StatusOK
		if n == 12 {
			want = http.StatusTooManyRequests
		}
		require.Equal(t, want, w.Code)
		require.False(t, strings.Contains(w.Body.String(), canary))
		require.False(t, strings.Contains(w.Header().Get("Location"), canary))
	}
	require.NotEmpty(t, logs.Len())
	require.False(t, strings.Contains(logs.String(), canary))
}

func (s *Server) PublishDecisionInstance(store *DecisionSessions) (func() error, error) {
	addr, err := net.ResolveTCPAddr("tcp", net.JoinHostPort(s.config.Bind, s.config.Port))
	if err != nil {
		return nil, err
	}
	return s.publishDecisionInstance(store, addr)
}

func localProofRequest(t *testing.T, r *http.Request) *http.Request {
	t.Helper()
	addr, err := net.ResolveTCPAddr("tcp", r.Host)
	require.NoError(t, err)
	return r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr))
}

func TestDecisionProof_AddressFields_DistinctResults(t *testing.T) {
	s, _ := sessionServer(t, testSessionFiles(t))
	r := s.decisionInstance.record
	nonce := randomSessionValue()
	other := r
	other.Host = "::1"
	require.False(t, r.proof(nonce) == other.proof(nonce))
	other = r
	other.Port = "1"
	require.False(t, r.proof(nonce) == other.proof(nonce))
}

func TestDecisionProof_ListenerAddress_UsesAcceptedConnection(t *testing.T) {
	s := newDecisionServer(t, "localhost", &stubDecisionAPI{})
	t.Cleanup(s.wsHub.Close)
	addr := &net.TCPAddr{IP: net.IPv6loopback, Port: 9123}
	stop, err := s.publishDecisionInstance(testSessionFiles(t), addr)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, stop()) })
	require.Equal(t, "::1", s.decisionInstance.record.Host)
	require.Equal(t, "9123", s.decisionInstance.record.Port)
	for _, mode := range []string{"ok", "other host", "other port", "missing", "header", "two", "invalid", "origin", "unmarked", "closed"} {
		r := httptest.NewRequest(http.MethodPost, "http://"+addr.String()+proofPath, nil)
		r.RemoteAddr = "[::1]:9100"
		r.Header.Set("X-Requested-With", "mtix")
		r.Header.Set("X-Mtix-Nonce", randomSessionValue())
		local := *addr
		switch mode {
		case "other host":
			local.IP = net.IPv4(127, 0, 0, 1)
		case "other port":
			local.Port++
		case "header":
			r.Host = "127.0.0.1:9123"
		case "two":
			r.Header.Add("X-Mtix-Nonce", randomSessionValue())
		case "invalid":
			r.Header.Set("X-Mtix-Nonce", "invalid")
		case "origin":
			r.Header.Set("Origin", "https://example.org")
		case "unmarked":
			r.Header.Del("X-Requested-With")
		case "closed":
			s.decisionInstance.store.closing.Store(true)
		}
		if mode != "missing" {
			r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &local))
		}
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		if mode == "ok" {
			require.Equal(t, http.StatusOK, w.Code)
		} else {
			require.NotEqual(t, http.StatusOK, w.Code, mode)
		}
	}
}

func TestDecisionDiscovery_RetiredEntries_NoRequests(t *testing.T) {
	store := testSessionFiles(t)
	s, _ := sessionServer(t, store)
	var count atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { count.Add(1) }))
	t.Cleanup(other.Close)
	r := s.decisionInstance.record
	for n := range 20 {
		if n == 19 {
			var err error
			r.Host, r.Port, err = net.SplitHostPort(other.Listener.Addr().String())
			require.NoError(t, err)
		}
		r.ID = randomSessionValue()
		data, err := json.Marshal(r)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(store.dir, r.name()), data, 0600))
	}
	live, unavailable, err := store.Discover(t.Context())
	require.NoError(t, err)
	require.Empty(t, unavailable)
	require.Len(t, live, 1)
	require.Zero(t, count.Load())
	files, err := filepath.Glob(filepath.Join(store.dir, "*.serve"))
	require.NoError(t, err)
	require.Len(t, files, 1)
}

func TestDecisionDiscovery_ChangedRecord_RejectsLink(t *testing.T) {
	for _, mode := range []string{"contents", "permissions", "link"} {
		store := testSessionFiles(t)
		s, _ := sessionServer(t, store)
		live, _, err := store.Discover(t.Context())
		require.NoError(t, err)
		require.Len(t, live, 1)
		r := s.decisionInstance.record
		name := filepath.Join(store.dir, r.name())
		switch mode {
		case "contents":
			r.Key = randomSessionValue()
			data, marshalErr := json.Marshal(r)
			require.NoError(t, marshalErr)
			require.NoError(t, os.WriteFile(name, data, 0600))
		case "permissions":
			require.NoError(t, os.Chmod(name, 0644))
		case "link":
			require.NoError(t, os.Link(name, name+".copy"))
		}
		_, _, err = store.Discover(t.Context())
		if mode != "contents" {
			require.Error(t, err)
		}
		token, err := store.Mint(t.Context(), live[0], "reader", time.Now())
		require.Error(t, err)
		require.True(t, token == "")
	}
}

func TestDecisionDiscovery_ResponseHandling_RequiresMatchingReply(t *testing.T) {
	for _, mode := range []string{"redirect", "wrong", "cancel"} {
		ctx, cancel := context.WithCancel(t.Context())
		var calls atomic.Int32
		var unexpected atomic.Bool
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.RequestURI != proofPath || r.Method != http.MethodPost || r.ContentLength != 0 ||
				!sessionValueOK(r.Header.Get("X-Mtix-Nonce")) || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
				unexpected.Store(true)
			}
			switch mode {
			case "redirect":
				http.Redirect(w, r, "/other", http.StatusFound)
			case "wrong":
				_, _ = w.Write([]byte("different"))
			case "cancel":
				cancel()
				<-r.Context().Done()
			}
		}))
		host, port, err := net.SplitHostPort(ts.Listener.Addr().String())
		require.NoError(t, err)
		record := instanceRecord{ID: randomSessionValue(), Host: host, Port: port, Board: "test", Key: randomSessionValue(), PID: os.Getpid()}
		ok := record.live(ctx)
		cancel()
		ts.Close()
		require.False(t, ok)
		require.Equal(t, int32(1), calls.Load())
		require.False(t, unexpected.Load())
	}
}
