// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func announceTestInstance(t *testing.T, port int, instance string) {
	t.Helper()
	cfg := newAnnounceTestCfg(t, time.Unix(0, 0), &bytes.Buffer{})
	cfg.port = strconv.Itoa(port)
	cfg.instanceID = instance
	t.Cleanup(announceServe(cfg))
}

func TestDecisionsShow_Interactive_PrintsAddressOnce(t *testing.T) {
	decisionsFixture(t)
	id, short := raiseOnTicket(t, "Review now?")
	port := startFakeServe(t, 6849)
	out := mustDecisions(t, "s\n", "show", short, "--as", testFounder)
	require.Equal(t, 1, strings.Count(out, decisionAddress(port, id)+"\n"))
}

func TestDecisionsShow_Redirect_DoesNotFollowHealthProbe(t *testing.T) {
	decisionsFixture(t)
	_, short := raiseOnTicket(t, "Review now?")
	var followed atomic.Bool
	instance := rand.Text()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("X-Mtix-Serve-Instance", instance)
		if req.URL.Path == "/health" {
			http.Redirect(w, req, "/other", http.StatusFound)
			return
		}
		followed.Store(true)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(server.Close)
	port := server.Listener.Addr().(*net.TCPAddr).Port
	announceTestInstance(t, port, instance)
	fields := showJSONFields(t, short)
	require.NotContains(t, fields, "url")
	require.Contains(t, fields["url_hint"], "mtix serve")
	require.False(t, followed.Load())
}
