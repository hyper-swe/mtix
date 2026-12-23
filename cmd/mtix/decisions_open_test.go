// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	mtixhttp "github.com/hyper-swe/mtix/internal/api/http"

	"github.com/hyper-swe/mtix/internal/oplocal"
	"github.com/hyper-swe/mtix/internal/service"
)

func openFixture(t *testing.T) {
	t.Helper()
	decisionsFixture(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
}

func openIdentity(t *testing.T) {
	t.Helper()
	_, err := app.configSvc.Set("author_id", "reviewer")
	require.NoError(t, err)
}

func TestDecisionsOpenIdentityAndDiscovery(t *testing.T) {
	openFixture(t)
	_, _, err := runDecisions(t, "", "open")
	require.Equal(t, service.DecisionIdentityRequired, service.DecisionErrorCode(err))
	useDecisionEnv(t, false)
	_, _, err = runDecisions(t, "", "open", "--revoke")
	require.NoError(t, err)
	useDecisionEnv(t, true)
	openIdentity(t)
	out, _, err := runDecisions(t, "", "open")
	require.ErrorContains(t, err, "start mtix serve first")
	require.True(t, out == "")
	useDecisionEnv(t, false)
	requireOpenRefused(t)
	for _, name := range oplocal.HarnessMarkersUnset(nil) {
		useDecisionEnv(t, true, name+"=present")
		requireOpenRefused(t)
	}
	useDecisionEnv(t, false)
	_, _, err = runDecisions(t, "", "open", "--revoke")
	require.NoError(t, err)
}

func requireOpenRefused(t *testing.T) {
	t.Helper()
	out, diagnostic, err := runDecisions(t, "", "open")
	require.Error(t, err)
	require.False(t, strings.Contains(out+diagnostic+err.Error(), "#token="))
	require.NotContains(t, err.Error(), "start mtix serve first")
}

func mintForServe(t *testing.T, base string) (string, string) {
	t.Helper()
	out, diagnostic, err := runDecisions(t, "", "open")
	require.NoError(t, err)
	u, parseErr := url.Parse(strings.TrimSpace(out))
	require.True(t, parseErr == nil)
	require.True(t, u.Scheme+"://"+u.Host == base && u.Path == "/decisions" && len(u.Query().Get("open")) == 43)
	token, ok := strings.CutPrefix(u.Fragment, "token=")
	require.True(t, ok && len(token) >= 43 && !strings.Contains(diagnostic, token))
	files, err := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".config", "mtix", "decisions", "sessions", "*.json"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	raw, err := os.ReadFile(files[0])
	require.NoError(t, err)
	require.True(t, json.Valid(raw) && !strings.Contains(string(raw), token))
	info, err := os.Stat(files[0])
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	return token, files[0]
}

func exchangeForServe(t *testing.T, base, token, origin string) serveReply {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"token": token})
	require.NoError(t, err)
	return callServe(t, http.MethodPost, base+"/api/v1/decisions/session", string(raw),
		map[string]string{"Origin": origin, "Content-Type": "application/json", "X-Requested-With": "mtix"})
}

func noIssue(t *testing.T, r serveReply, token string) {
	t.Helper()
	require.True(t, r.status >= 400 && r.header.Get("Set-Cookie") == "" && r.body["secret"] == nil)
	body, err := json.Marshal(r.body)
	require.NoError(t, err)
	require.False(t, strings.Contains(string(body), token))
}

func TestDecisionsOpenExchangeAndRevoke(t *testing.T) {
	openFixture(t)
	openIdentity(t)
	base := startServeCommand(t)
	token, _ := mintForServe(t, base)
	for _, origin := range []string{"", "https://example.invalid", base + ".invalid"} {
		r := exchangeForServe(t, base, token, origin)
		noIssue(t, r, token)
		require.Equal(t, "ORIGIN_MISMATCH", r.code())
	}
	r := exchangeForServe(t, base, token, base)
	require.Equal(t, http.StatusOK, r.status)
	pair := issuedPair(t, r, base, token)
	replay := exchangeForServe(t, base, token, base)
	noIssue(t, replay, token)
	require.Equal(t, "TOKEN_INVALID", replay.code())
	root := base + "/api/v1/decisions"
	_, short := raiseOnTicket(t, "Review?")
	endpoint := root + "/" + short + "/set-aside"
	allowed := callServe(t, http.MethodPost, endpoint, "", pair)
	require.Equal(t, 200, allowed.status)
	_, _, err := runDecisions(t, "", "open", "--revoke")
	require.NoError(t, err)
	events, acks := storedDecisionRows(t)
	denied := callServe(t, http.MethodPost, endpoint, "", pair)
	require.Equal(t, "SESSION_REQUIRED", denied.code())
	afterEvents, afterAcks := storedDecisionRows(t)
	require.Equal(t, events, afterEvents)
	require.Equal(t, acks, afterAcks)
}

func issuedPair(t *testing.T, r serveReply, base, token string) map[string]string {
	t.Helper()
	response := http.Response{Header: r.header}
	cookies := response.Cookies()
	require.True(t, len(cookies) == 1)
	c := cookies[0]
	u, err := url.Parse(base)
	require.NoError(t, err)
	require.Equal(t, "mtix_dsess_"+u.Port(), c.Name)
	require.True(t, c.HttpOnly && c.SameSite == http.SameSiteStrictMode && c.Path == "/api/v1/decisions")
	require.Equal(t, 12*int(time.Hour/time.Second), c.MaxAge)
	secret, ok := r.body["secret"].(string)
	require.True(t, ok && len(secret) >= 43 && token != secret && !strings.Contains(c.Value, secret))
	return map[string]string{"Cookie": c.Name + "=" + c.Value, "X-Mtix-Session": secret, "Origin": base, "X-Requested-With": "mtix"}
}

func TestDecisionsOpenWrongModeAndExpired(t *testing.T) {
	openFixture(t)
	openIdentity(t)
	base := startServeCommand(t)
	token, file := mintForServe(t, base)
	require.NoError(t, os.Chmod(file, 0o644))
	invalid := exchangeForServe(t, base, token, base)
	noIssue(t, invalid, token)
	require.Equal(t, "TOKEN_INVALID", invalid.code())
	require.NoError(t, os.Chmod(file, 0o600))
	app.decisionEnv.now = func() time.Time { return time.Now().UTC().Add(-6 * time.Minute) }
	old, _ := mintForServe(t, base)
	expired := exchangeForServe(t, base, old, base)
	noIssue(t, expired, old)
	require.Equal(t, "TOKEN_EXPIRED", expired.code())
}

func TestDecisionsOpenConfiguredAnswerer(t *testing.T) {
	openFixture(t)
	openIdentity(t)
	_, err := app.configSvc.Set("decisions.answer_as", "founder")
	require.NoError(t, err)
	reloaded, err := service.NewConfigService(filepath.Join(app.mtixDir, "config.yaml"))
	require.NoError(t, err)
	id, err := reloaded.Get("decisions.answer_as")
	require.NoError(t, err)
	require.Equal(t, "founder", id)
	base := startServeCommand(t)
	token, _ := mintForServe(t, base)
	_, err = app.configSvc.Set("decisions.answer_as", "other")
	require.NoError(t, err)
	exchange := exchangeForServe(t, base, token, base)
	require.Equal(t, 200, exchange.status)
	pair := issuedPair(t, exchange, base, token)
	view := callServe(t, http.MethodGet, base+"/api/v1/decisions", "", pair)
	require.Equal(t, 200, view.status)
	viewer, ok := view.body["viewer"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "founder", viewer["id"])
}

func TestDecisionsOpenFlagsAndPort(t *testing.T) {
	openFixture(t)
	openIdentity(t)
	base := startServeCommand(t)
	u, err := url.Parse(base)
	require.NoError(t, err)
	for _, args := range [][]string{{"--as", "other"}, {"--json"}, {"--port", "0"}, {"--port", "65536"}, {"--port", "1"}, {"--port", u.Port(), "--revoke"}} {
		out, _, runErr := runDecisions(t, "", append([]string{"open"}, args...)...)
		require.Error(t, runErr)
		require.True(t, out == "")
	}
	out, _, err := runDecisions(t, "", "open", "--port", u.Port())
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(out, base+"/decisions?open="))
	_, err = app.configSvc.Set("decisions.answer_as", "cli")
	require.NoError(t, err)
	_, _, err = runDecisions(t, "", "open")
	require.Equal(t, service.DecisionIdentityRequired, service.DecisionErrorCode(err))
}

func TestDecisionsOpenChoosePort(t *testing.T) {
	ports := []string{"3012", "3011"}
	_, err := decisionPort(ports, "")
	require.ErrorContains(t, err, "--port")
	require.ErrorContains(t, err, "3011")
	require.ErrorContains(t, err, "3012")
	index, err := decisionPort(ports, "3011")
	require.NoError(t, err)
	require.Equal(t, 1, index)
	_, err = decisionPort([]string{"3011", "3011"}, "3011")
	require.Error(t, err)
	require.True(t, shouldSkipAutoImport("decisions open"))
	require.Equal(t, freshnessProtocol, fixedCommandFreshness("decisions open"))
}

func TestDecisionsOpenListedAnswerer(t *testing.T) {
	openFixture(t)
	app.authorID = "operator"
	openIdentity(t)
	_, short := raiseOnTicket(t, "Proceed?", "--answerer", "reviewer")
	port, stop := startRealServe(t, app.mtixDir)
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	token, _ := mintForServe(t, base)
	r := exchangeForServe(t, base, token, base)
	require.Equal(t, 200, r.status)
	pair := issuedPair(t, r, base, token)
	endpoint := base + "/api/v1/decisions/" + short
	require.Equal(t, 200, callServe(t, http.MethodPost, endpoint+"/set-aside", "", pair).status)
	personal := callServe(t, http.MethodGet, endpoint, "", pair)
	require.Contains(t, personal.body["view_flags"], "set_aside")
	guest := callServe(t, http.MethodGet, endpoint, "", map[string]string{"If-None-Match": personal.header.Get("ETag")})
	require.Equal(t, 200, guest.status)
	require.NotEqual(t, personal.header.Get("ETag"), guest.header.Get("ETag"))
	require.NotContains(t, guest.body["view_flags"], "set_aside")
	pair["Content-Type"] = "application/json"
	saved := callServe(t, http.MethodPost, endpoint+"/answers", `{"option":"approve","request_key":"listed"}`, pair)
	require.Equal(t, 201, saved.status)
	timeline := saved.body["timeline"].([]any)
	require.Equal(t, "reviewer", timeline[len(timeline)-1].(map[string]any)["author"])
	_, err := app.configSvc.Set("decisions.answer_as", testFounder)
	require.NoError(t, err)
	second, _ := mintForServe(t, base)
	other := issuedPair(t, exchangeForServe(t, base, second, base), base, second)
	require.NotContains(t, callServe(t, http.MethodGet, endpoint, "", other).body["view_flags"], "set_aside")
	stop()
	require.NoError(t, initApp(&cobra.Command{Use: "test"}, ""))
	startServeRun(t, app.mtixDir, func(_ int) error { return runServeWith(serveConfig("127.0.0.1", port)) })
	denied := callServe(t, http.MethodPost, endpoint+"/set-aside", "", pair)
	require.Equal(t, 401, denied.status)
	require.Equal(t, "SESSION_REQUIRED", denied.code())
}

func TestDecisionOpenOutputAndAuthor(t *testing.T) {
	openFixture(t)
	openIdentity(t)
	t.Setenv("MTIX_AUTHOR_ID", "process")
	app.authorID = "process"
	base := startServeCommand(t)
	token, path := mintForServe(t, base)
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	app.decisionEnv.promptTTY = func(io.Writer) bool { return false }
	ok, _ := app.decisionEnv.human()
	require.True(t, ok)
	out, diagnostic, err := runDecisions(t, "", "open")
	require.ErrorContains(t, err, "terminal")
	require.True(t, out == "" && diagnostic == "")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.True(t, string(before) == string(after))
	pair := issuedPair(t, exchangeForServe(t, base, token, base), base, token)
	view := callServe(t, http.MethodGet, base+"/api/v1/decisions", "", pair)
	require.Equal(t, 200, view.status)
	require.Equal(t, "reviewer", view.body["viewer"].(map[string]any)["id"])
}

func openLivePort(t *testing.T) string {
	return openTestPort(t, nil)
}

func openTestPort(t *testing.T, handler http.Handler) string {
	t.Helper()
	ts := httptest.NewUnstartedServer(nil)
	_, port, err := net.SplitHostPort(ts.Listener.Addr().String())
	require.NoError(t, err)
	srv := mtixhttp.NewServer(mtixhttp.Services{}, app.logger, mtixhttp.ServerConfig{Bind: "127.0.0.1", Port: port}, time.Now)
	wireDecisionReader(srv, time.Now)
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.Background())) })
	t.Cleanup(serveDecisionSessions(srv, ts.Listener))
	if handler == nil {
		handler = srv.Router()
	}
	ts.Config.Handler = handler
	ts.Start()
	t.Cleanup(ts.Close)
	return port
}

func TestDecisionOpenMultipleLivePorts(t *testing.T) {
	openFixture(t)
	openIdentity(t)
	a, b := openLivePort(t), openLivePort(t)
	out, _, err := runDecisions(t, "", "open")
	require.ErrorContains(t, err, "--port")
	require.ErrorContains(t, err, a)
	require.ErrorContains(t, err, b)
	require.True(t, out == "")
	out, _, err = runDecisions(t, "", "open", "--port", b)
	require.NoError(t, err)
	base := "http://127.0.0.1:" + b
	address, err := url.Parse(strings.TrimSpace(out))
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(out, base+"/decisions?open="))
	token, found := strings.CutPrefix(address.Fragment, "token=")
	require.True(t, found)
	require.Equal(t, 200, exchangeForServe(t, base, token, base).status)
}

func TestDecisionOpen_RepeatedVisits_DistinctAddresses(t *testing.T) {
	openFixture(t)
	openIdentity(t)
	openLivePort(t)
	last := ""
	for range 2 {
		out, _, err := runDecisions(t, "", "open")
		require.NoError(t, err)
		u, err := url.Parse(strings.TrimSpace(out))
		require.True(t, err == nil)
		q := u.Query().Get("open")
		require.True(t, len(q) == 43 && q != last && u.RawQuery == "open="+q)
		require.True(t, strings.HasPrefix(u.Fragment, "token=") && !strings.Contains(u.Fragment, q))
		last = q
	}
}

func TestDecisionOpen_UnavailablePort_ReportsBeforeSelection(t *testing.T) {
	openFixture(t)
	openIdentity(t)
	other := openLivePort(t)
	var calls atomic.Int32
	port := openTestPort(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	for _, args := range [][]string{{"open"}, {"open", "--port", port}} {
		out, diagnostic, err := runDecisions(t, "", args...)
		require.Error(t, err)
		require.Contains(t, diagnostic+err.Error(), port)
		require.Contains(t, diagnostic+err.Error(), "does not answer")
		require.Contains(t, err.Error(), "try again")
		require.True(t, out == "")
	}
	out, _, err := runDecisions(t, "", "open", "--port", other)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(out, "http://127.0.0.1:"+other+"/decisions?open="))
	require.Equal(t, int32(2), calls.Load())
}
