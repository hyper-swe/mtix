// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package http

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSessionLifecycleContention(t *testing.T) {
	store := testSessionFiles(t)
	s := newDecisionServer(t, "127.0.0.1", nil)
	t.Cleanup(s.wsHub.Close)
	store.mu.Lock()
	start := make(chan error, 1)
	go func() { _, err := s.PublishDecisionInstance(store); start <- err }()
	select {
	case err := <-start:
		store.mu.Unlock()
		require.ErrorIs(t, err, errSessionBusy)
	case <-time.After(3 * time.Second):
		store.mu.Unlock()
		t.Fatal("start blocked")
	}
	stop, err := s.PublishDecisionInstance(store)
	require.NoError(t, err)
	held := store.held
	store.mu.Lock()
	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()
	select {
	case err = <-stopped:
		_, statErr := held.Stat()
		store.mu.Unlock()
		require.NoError(t, statErr)
		require.ErrorIs(t, err, ErrDecisionCleanupPending)
	case <-time.After(3 * time.Second):
		store.mu.Unlock()
		t.Fatal("stop blocked")
	}
	require.Error(t, store.Revoke())
	require.Eventually(t, func() bool { _, statErr := held.Stat(); return os.IsNotExist(statErr) || statErr != nil }, 3*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool {
		_, statErr := os.Stat(filepath.Join(store.dir, s.decisionInstance.record.name()))
		return os.IsNotExist(statErr)
	}, 3*time.Second, 10*time.Millisecond)
}

func TestSessionDiscoverCancel(t *testing.T) {
	store := testSessionFiles(t)
	store.mu.Lock()
	defer store.mu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan error, 1)
	go func() { _, _, err := store.Discover(ctx); done <- err }()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("discover ignored cancellation")
	}
}

func TestDecisionTransportShutdown(t *testing.T) {
	for _, body := range []bool{true, false} {
		t.Run(fmt.Sprint(body), func(t *testing.T) {
			store := testSessionFiles(t)
			s := newDecisionServer(t, "127.0.0.1", nil)
			entered, done := make(chan struct{}), make(chan error, 1)
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				if body {
					_, err := io.ReadAll(r.Body)
					done <- err
					return
				}
				_, err := w.Write(make([]byte, 16<<20))
				done <- err
			})
			ts := transportListener(handler, 200*time.Millisecond)
			defer ts.Close()
			s.httpSrv = ts.Config
			_, port, err := net.SplitHostPort(ts.Listener.Addr().String())
			require.NoError(t, err)
			s.config.Port = port
			stop, err := s.PublishDecisionInstance(store)
			require.NoError(t, err)
			ts.Start()
			conn, err := net.DialTimeout("tcp", ts.Listener.Addr().String(), time.Second)
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			err = sendDecisionRequest(conn, ts.Listener.Addr(), body)
			require.NoError(t, err)
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("no request")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			require.NoError(t, s.Shutdown(ctx))
			require.ErrorIs(t, <-done, os.ErrDeadlineExceeded)
			require.NoError(t, stop())
			require.NoFileExists(t, filepath.Join(store.dir, s.decisionInstance.record.name()))
			fresh, err := NewDecisionSessions(store.board)
			require.NoError(t, err)
			require.NoError(t, fresh.Revoke())
		})
	}
}

func sendDecisionRequest(conn net.Conn, addr net.Addr, slowBody bool) error {
	size := 1
	if slowBody {
		size = 64
	}
	_, err := fmt.Fprintf(conn, "POST /api/v1/decisions/session HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\n\r\nx", addr, size)
	return err
}

func TestDecisionDeadlineLeavesStreamsAlone(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		time.Sleep(100 * time.Millisecond)
		_, _ = io.WriteString(w, "next")
	})
	ts := transportListener(handler, 20*time.Millisecond)
	ts.Start()
	defer ts.Close()
	for _, path := range []string{"/events", "/api/v1/nodes"} {
		res, err := ts.Client().Get(ts.URL + path)
		require.NoError(t, err)
		data, err := io.ReadAll(res.Body)
		require.NoError(t, res.Body.Close())
		require.NoError(t, err)
		require.Equal(t, "next", string(data))
	}
}

func transportListener(h http.Handler, d time.Duration) *httptest.Server {
	ts := httptest.NewUnstartedServer(nil)
	ts.Config = newHTTPServer(ts.Listener.Addr().String(), h, d)
	return ts
}

type shutdownAdmin struct {
	AdminWriter
	closed bool
}

func (a *shutdownAdmin) Close() error { a.closed = true; return io.ErrClosedPipe }

func TestForcedDecisionShutdown(t *testing.T) {
	s := newDecisionServer(t, "127.0.0.1", nil)
	admin := &shutdownAdmin{}
	s.adminWriter = admin
	entered, release := make(chan struct{}), make(chan struct{})
	ts := transportListener(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(entered)
		<-release
	}), time.Second)
	defer ts.Close()
	defer close(release)
	s.httpSrv = ts.Config
	ts.Start()
	conn, err := net.DialTimeout("tcp", ts.Listener.Addr().String(), time.Second)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = fmt.Fprintf(conn, "GET /api/v1/decisions HTTP/1.1\r\nHost: %s\r\n\r\n", ts.Listener.Addr())
	require.NoError(t, err)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("no request")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err = s.Shutdown(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.True(t, admin.closed)
	require.ErrorIs(t, err, io.ErrClosedPipe)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(time.Second)))
	_, err = conn.Read(make([]byte, 1))
	require.Error(t, err)
	require.False(t, errors.Is(err, os.ErrDeadlineExceeded))
}

func TestDecisionReceiptAfterSlowCommit(t *testing.T) {
	ts := transportListener(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(250 * time.Millisecond)
		_, _ = io.WriteString(w, "saved answer")
	}), 100*time.Millisecond)
	defer ts.Close()
	ts.Start()
	res, err := ts.Client().Post(ts.URL+"/api/v1/decisions/answer", "application/json", nil)
	require.NoError(t, err)
	b, err := io.ReadAll(res.Body)
	require.NoError(t, res.Body.Close())
	require.NoError(t, err)
	require.Equal(t, "saved answer", string(b))
}
