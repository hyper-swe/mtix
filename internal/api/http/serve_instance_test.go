// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHealth_Instance_OnlyLocalSuccessfulHealth(t *testing.T) {
	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, nil))
	probe := func(s *serverFixture, peer, path string) string {
		req := newLocalRequest(http.MethodGet, path, nil)
		req.RemoteAddr = peer
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, req)
		id := w.Header().Get("X-Mtix-Serve-Instance")
		if id != "" {
			require.Equal(t, http.StatusOK, w.Code)
			require.NotContains(t, w.Body.String(), id)
			require.NotContains(t, log.String(), id)
		}
		return id
	}
	const local = "127.0.0.1:12345"
	cfg := ServerConfig{Bind: "127.0.0.1", Port: "0"}
	first := testServerWith(t, logger, cfg)
	id := probe(first, local, "/health")
	require.NotEmpty(t, id)
	require.Equal(t, id, probe(first, local, "/health"))
	require.Empty(t, probe(first, local, "/"))
	require.Empty(t, probe(first, "192.0.2.1:12345", "/health"))
	second := probe(testServerWith(t, logger, cfg), local, "/health")
	require.NotEmpty(t, second)
	require.NotEqual(t, id, second)
	cfg.Bind = "0.0.0.0"
	require.Empty(t, probe(testServerWith(t, logger, cfg), local, "/health"))
}
