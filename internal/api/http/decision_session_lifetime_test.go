// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package http

import (
	"context"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/testutil/hostguard"
)

func TestDecisionOperatorRevoke(t *testing.T) {
	for _, id := range []string{"founder", "other", ""} {
		t.Setenv("MTIX_AUTHOR_ID", id)
		store := testSessionFiles(t)
		s, ref := exchangeFixture(t, store)
		a := webPair(t, s)
		token, err := store.mintLink(s.decisionInstance.record, "other", fixedNow())
		require.NoError(t, err)
		view := decodeMap(t, exchangeResponse(s, a.request("", false)))
		require.Equal(t, "founder", view["viewer"].(map[string]any)["id"])
		peer, err := NewDecisionSessions(store.board)
		require.NoError(t, err)
		require.NoError(t, peer.Revoke())
		rejectedExchange(t, exchangeResponse(s, exchangeRequest(token)), token)
		requireWebRefused(t, s, a.request("/"+ref+"/answers", true))
	}
}

func TestDecisionElapsedDeadline(t *testing.T) {
	s, id := exchangeFixture(t, testSessionFiles(t))
	elapsed := time.Duration(0)
	s.decisionInstance.elapsed = func() time.Duration { return elapsed }
	pair := webPair(t, s)
	elapsed = 12*time.Hour - time.Nanosecond
	require.NotNil(t, decodeMap(t, exchangeResponse(s, pair.request("", false)))["viewer"])
	elapsed++
	requireWebRefused(t, s, pair.request("/"+id+"/answers", true))
	require.Nil(t, decodeMap(t, exchangeResponse(s, pair.request("", false)))["viewer"])
}

func TestDecisionMarkerDeadline(t *testing.T) {
	for _, expire := range []bool{true, false} {
		store := testSessionFiles(t)
		s, _ := exchangeFixture(t, store)
		token := testLink(t, s, fixedNow())
		ctx, cancel := context.WithCancel(t.Context())
		store.beforePublish = func(stage string) error {
			if stage == "issue" {
				if expire {
					s.clock = func() time.Time { return fixedNow().Add(5 * time.Minute) }
				} else {
					cancel()
				}
			}
			return nil
		}
		w := exchangeResponse(s, exchangeRequest(token).WithContext(ctx))
		cancel()
		require.Zero(t, len(s.decisionInstance.sessions))
		if expire {
			require.Equal(t, 401, w.Code)
			require.Equal(t, "TOKEN_EXPIRED", errCode(t, w))
			noExchangeCredentials(t, w, token)
		} else {
			rejectedExchange(t, w, token)
		}
	}
}

func TestDecisionRecordSize(t *testing.T) {
	store := testSessionFiles(t)
	s, _ := exchangeFixture(t, store)
	valid := testLink(t, s, fixedNow())
	for _, id := range []string{strings.Repeat("a", 8200), strings.Repeat("<", 1500)} {
		got, err := store.mintLink(s.decisionInstance.record, id, fixedNow())
		require.Error(t, err)
		require.True(t, got == "")
		fresh, err := NewDecisionSessions(store.board)
		require.NoError(t, err)
		require.NoError(t, fresh.locked(false, func(_ *os.Root, state *sessionState) error {
			require.True(t, state.TokenHash == sessionHash(valid))
			return nil
		}))
	}
	issuedPair(t, exchangeResponse(s, exchangeRequest(valid)))
}

func markerChild(t *testing.T, dir string) {
	t.Helper()
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer func() { require.NoError(t, root.Close()) }()
	_, err = os.Stdout.WriteString("ready")
	require.NoError(t, err)
	_, err = io.ReadAll(os.Stdin)
	require.NoError(t, err)
	result := "lost"
	if markLink(root, "board", sessionHash("test-marker")) == nil {
		result = "wins"
	}
	_, err = os.Stdout.WriteString(result)
	require.NoError(t, err)
}

func TestDecisionMarkerProcesses(t *testing.T) {
	if dir := os.Getenv("MTIX_TEST_MARKER_DIR"); dir != "" {
		markerChild(t, dir)
		return
	}
	dir := t.TempDir()
	exe, err := os.Executable()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var commands []*exec.Cmd
	var inputs []io.WriteCloser
	var outputs []io.ReadCloser
	for range 2 {
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestDecisionMarkerProcesses$")
		cmd.Env = append(hostguard.Environ(), "MTIX_TEST_MARKER_DIR="+dir)
		in, err := cmd.StdinPipe()
		require.NoError(t, err)
		out, err := cmd.StdoutPipe()
		require.NoError(t, err)
		require.NoError(t, cmd.Start())
		commands = append(commands, cmd)
		inputs = append(inputs, in)
		outputs = append(outputs, out)
	}
	for _, out := range outputs {
		buf := make([]byte, 5)
		_, err = io.ReadFull(out, buf)
		require.NoError(t, err)
		require.Equal(t, "ready", string(buf))
	}
	for _, in := range inputs {
		require.NoError(t, in.Close())
	}
	var results []string
	for n, out := range outputs {
		raw, readErr := io.ReadAll(out)
		require.NoError(t, readErr)
		require.NoError(t, commands[n].Wait())
		require.True(t, len(raw) >= 4)
		results = append(results, string(raw[:4]))
	}
	require.ElementsMatch(t, []string{"wins", "lost"}, results)
}

func startExchangeAddress(t *testing.T, store *DecisionSessions, addr string) (*Server, func()) {
	t.Helper()
	api, _ := answerFixture(t)
	s := newDecisionServer(t, "127.0.0.1", api.DecisionService)
	t.Cleanup(s.wsHub.Close)
	ts := httptest.NewUnstartedServer(s.Router())
	if addr != "" {
		require.NoError(t, ts.Listener.Close())
		listener, err := net.Listen("tcp", addr)
		require.NoError(t, err)
		ts.Listener = listener
	}
	_, port, err := net.SplitHostPort(ts.Listener.Addr().String())
	require.NoError(t, err)
	s.config.Port = port
	stop, err := s.PublishDecisionInstance(store)
	require.NoError(t, err)
	ts.Start()
	return s, func() { ts.Close(); require.NoError(t, stop()) }
}

func TestDecisionRestartSameAddress(t *testing.T) {
	store := testSessionFiles(t)
	s, stop := startExchangeAddress(t, store, "")
	addr := "127.0.0.1:" + s.config.Port
	exchange := func(s *Server, token string) *httptest.ResponseRecorder {
		r := exchangeRequest(token)
		r.Host = addr
		r.Header.Set("Origin", "http://"+addr)
		return exchangeResponse(s, r)
	}
	spent := testLink(t, s, fixedNow())
	require.Equal(t, 200, exchange(s, spent).Code)
	pending := testLink(t, s, fixedNow())
	stop()
	fresh, err := NewDecisionSessions(store.board)
	require.NoError(t, err)
	next, closeNext := startExchangeAddress(t, fresh, addr)
	defer closeNext()
	require.True(t, next.decisionInstance.record.ID != s.decisionInstance.record.ID)
	rejectedExchange(t, exchange(next, spent), spent)
	rejectedExchange(t, exchange(next, pending), pending)
	require.Zero(t, len(next.decisionInstance.sessions))
	require.Equal(t, 200, exchange(next, testLink(t, next, fixedNow())).Code)
}

func TestDecisionProductionElapsedSource(t *testing.T) {
	s, _ := exchangeFixture(t, testSessionFiles(t))
	elapsed := s.decisionInstance.elapsed
	start := time.Now()
	before := elapsed()
	s.clock = func() time.Time { return fixedNow().Add(24 * time.Hour) }
	after := elapsed()
	require.GreaterOrEqual(t, after, before)
	require.LessOrEqual(t, after-before, time.Since(start))

	// Changing the system clock is not a test operation. Pin the production
	// source too: converting either reading to UTC loses the monotonic part.
	raw, err := os.ReadFile("decision_session_proof.go")
	require.NoError(t, err)
	source := strings.Join(strings.Fields(string(raw)), "")
	require.Contains(t, source, "started:=time.Now()s.decisionInstance=")
	require.Contains(t, source, "elapsed:func()time.Duration{returntime.Since(started)}")
}
