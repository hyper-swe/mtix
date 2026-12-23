// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package http

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/testutil/hostguard"
)

type sessionTransactionStore struct {
	service.DecisionStore
	check func()
}

func (s sessionTransactionStore) WriteDecision(ctx context.Context, w service.DecisionWrite) (service.DecisionWriteResult, error) {
	if w.Target == "" {
		return s.DecisionStore.WriteDecision(ctx, w)
	}
	build := w.Build
	w.Build = func(b service.DecisionBuild) (service.DecisionBuilt, error) {
		s.check()
		return build(b)
	}
	return s.DecisionStore.WriteDecision(ctx, w)
}

func TestDecisionTransactionLock(t *testing.T) {
	store := testSessionFiles(t)
	peer, err := NewDecisionSessions(store.board)
	require.NoError(t, err)
	revoked := make(chan error, 1)
	checked := false
	api, id := instrumentedAnswer(t, func(st service.DecisionStore) service.DecisionStore {
		return sessionTransactionStore{st, func() {
			if checked {
				return
			}
			checkSessionLockHeld(t, store)
			checked = true
			go func() { revoked <- peer.Revoke() }()
		}}
	})
	s := newDecisionServer(t, "127.0.0.1", api.DecisionService)
	t.Cleanup(s.wsHub.Close)
	stop, err := s.PublishDecisionInstance(store)
	require.NoError(t, err)
	defer func() { require.NoError(t, stop()) }()
	pair := webPair(t, s)
	w := exchangeResponse(s, pair.request("/"+id+"/answers", true))
	require.Equal(t, 201, w.Code)
	require.True(t, checked)
	select {
	case err = <-revoked:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("revoke did not finish")
	}
	requireWebRefused(t, s, pair.request("/"+id+"/answers", true))
}

func TestDecisionBlockedDelivery(t *testing.T) {
	if board := os.Getenv("MTIX_TEST_REVOKE_BOARD"); board != "" {
		store, err := NewDecisionSessions(board)
		require.NoError(t, err)
		require.NoError(t, store.Revoke())
		return
	}
	store := testSessionFiles(t)
	api, id := answerFixture(t)
	s := newDecisionServer(t, "127.0.0.1", api.DecisionService)
	t.Cleanup(s.wsHub.Close)
	stop, err := s.PublishDecisionInstance(store)
	require.NoError(t, err)
	pair := webPair(t, s)
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer func() { close(release); <-done }()
	w := &sessionCommitRecorder{httptest.NewRecorder(), func() { close(entered); <-release }}
	go func() { defer close(done); s.Router().ServeHTTP(w, pair.request("/"+id+"/answers", true)) }()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("no delivery")
	}
	exe, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestDecisionBlockedDelivery$")
	cmd.Env = append(hostguard.Environ(), "MTIX_TEST_REVOKE_BOARD="+store.board)
	require.NoError(t, cmd.Run())
	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()
	select {
	case err = <-stopped:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("registration blocked by response")
	}
}

func TestDecisionBusyBeforeCommit(t *testing.T) {
	store := testSessionFiles(t)
	s, id := exchangeFixture(t, store)
	pair := webPair(t, s)
	peer, err := NewDecisionSessions(store.board)
	require.NoError(t, err)
	require.NoError(t, peer.locked(false, func(_ *os.Root, _ *sessionState) error {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		result := make(chan *httptest.ResponseRecorder, 1)
		go func() { result <- exchangeResponse(s, pair.request("/"+id+"/answers", true).WithContext(ctx)) }()
		var w *httptest.ResponseRecorder
		select {
		case w = <-result:
		case <-time.After(3 * time.Second):
			t.Fatal("lock wait ignored context")
		}
		require.Equal(t, 503, w.Code)
		require.Equal(t, "BUSY", errCode(t, w))
		require.Contains(t, w.Body.String(), "This attempt did not write.")
		return nil
	}))
	require.Empty(t, decodeMap(t, exchangeResponse(s, pair.request("/"+id, false)))["answers"])
}

func TestDecisionAliasAndFrontend(t *testing.T) {
	store := testSessionFiles(t)
	s, _ := exchangeFixture(t, store)
	off := newDecisionServer(t, "127.0.0.1", s.decisionReads.(DecisionAPI))
	t.Cleanup(off.wsHub.Close)
	pair := webPair(t, s)
	for _, origin := range []string{"", "http://localhost:" + decTestPort} {
		for _, p := range []testWebPair{{}, pair} {
			r := p.request("", false)
			r.Host = "localhost:" + decTestPort
			if origin == "" {
				r.Header.Del("Origin")
			} else {
				r.Header.Set("Origin", origin)
			}
			old := exchangeResponse(off, r.Clone(t.Context()))
			require.Equal(t, 200, old.Code)
			w := exchangeResponse(s, r)
			require.Equal(t, old.Code, w.Code)
			require.Nil(t, decodeMap(t, w)["viewer"])
		}
	}
	r := testWebPair{}.request("", false)
	r.Header.Set("X-Mtix-Frontend-Token", "fixture")
	r.Header.Set("X-Test-Principal", "frontend-origin")
	r.Header.Set("Origin", "https://app.example")
	w := exchangeResponse(s, r)
	require.Equal(t, 200, w.Code)
	require.Equal(t, "user-1", decodeMap(t, w)["viewer"].(map[string]any)["id"])
	r.AddCookie(pair.cookie)
	requireWebRefused(t, s, r)
}

func TestDecisionBoundedReceipt(t *testing.T) {
	for _, fault := range []string{"overflow", "close"} {
		store := testSessionFiles(t)
		s, id := exchangeFixture(t, store)
		s.wsHub.Close()
		s.wsHub = NewWSHub(s.logger)
		t.Cleanup(s.wsHub.Close)
		pair := webPair(t, s)
		if fault == "overflow" {
			s.decisionInstance.responseLimit = 32
		} else {
			store.beforePublish = func(stage string) error {
				if stage == "closed" {
					return errSessionStore
				}
				return nil
			}
		}
		w := exchangeResponse(s, pair.request("/"+id+"/answers", true))
		store.beforePublish = nil
		require.Equal(t, 1, len(s.wsHub.broadcast))
		if fault == "overflow" {
			require.Equal(t, 500, w.Code)
			body := decodeMap(t, w)
			require.Equal(t, true, body["saved"])
			require.Equal(t, id, body["id"])
			require.NotEmpty(t, body["event_id"])
		} else {
			require.Equal(t, 201, w.Code)
		}
		view := decodeMap(t, exchangeResponse(s, pair.request("/"+id, false)))
		require.Len(t, view["answers"], 1)
	}
}

func TestDecisionExchangeAndReadDelivery(t *testing.T) {
	store := testSessionFiles(t)
	s, _ := exchangeFixture(t, store)
	check := func() {
		require.True(t, store.mu.TryLock(), "delivery still holds the session lock")
		store.mu.Unlock()
	}
	token := testLink(t, s, fixedNow())
	w := &sessionCommitRecorder{httptest.NewRecorder(), check}
	s.Router().ServeHTTP(w, exchangeRequest(token))
	c, secret := issuedPair(t, w.ResponseRecorder)
	pair := testWebPair{c, secret}
	read := &sessionCommitRecorder{httptest.NewRecorder(), check}
	s.Router().ServeHTTP(read, pair.request("", false))
	require.Equal(t, 200, read.Code)
}
