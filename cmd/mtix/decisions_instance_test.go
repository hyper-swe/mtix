// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/rand"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecisionsShow_HealthyListener_RequiresBoardAndInstance(t *testing.T) {
	for _, scenario := range []string{"other board", "reused pid", "dead pid", "old record", "old server", "duplicate", "unauthorized"} {
		t.Run(scenario, func(t *testing.T) {
			decisionsFixture(t)
			_, short := raiseOnTicket(t, "Show this board?")
			useDecisionEnv(t, false)
			instance := rand.Text()
			port := decisionTestListener(t, scenario, instance)
			board, err := filepath.EvalSymlinks(app.mtixDir)
			require.NoError(t, err)
			pid := os.Getpid()
			switch scenario {
			case "other board":
				board = t.TempDir()
			case "reused pid":
				instance = rand.Text()
			case "dead pid":
				binary, pathErr := os.Executable()
				require.NoError(t, pathErr)
				child := exec.CommandContext(t.Context(), binary, "-test.run=^$")
				require.NoError(t, child.Run())
				pid = child.Process.Pid
				require.False(t, isProcessAlive(pid))
			case "old record":
				instance = ""
			}
			data, encodeErr := json.Marshal(map[string]any{
				"host": "127.0.0.1", "port": port, "pid": pid, "board_dir": board, "instance_id": instance,
			})
			require.NoError(t, encodeErr)
			require.NoError(t, os.WriteFile(filepath.Join(app.mtixDir, serveRecordFile), data, 0600))
			out := mustDecisions(t, "", "show", short, "--as", testFounder)
			require.NotContains(t, out, "/decisions/")
			require.Contains(t, out, "mtix serve")
			fields := showJSONFields(t, short)
			require.NotContains(t, fields, "url")
			require.Contains(t, fields["url_hint"], "mtix serve")
		})
	}
}

func decisionTestListener(t *testing.T, scenario, instance string) int {
	t.Helper()
	const header = "X-Mtix-Serve-Instance"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.RequestURI != "/health" || r.Header.Get("Authorization") != "" ||
			r.Header.Get("Cookie") != "" || r.Header.Get(header) != "" {
			t.Error("expected only an anonymous health probe")
		}
		if scenario != "old server" {
			w.Header().Set(header, instance)
		}
		if scenario == "duplicate" {
			w.Header().Add(header, instance)
		}
		if scenario == "unauthorized" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": authRequiredCode}})
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().(*net.TCPAddr).Port
}
