// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package http

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDecisionServe_Hangup_RespectsStartupSetting(t *testing.T) {
	const setting = "MTIX_TEST_SERVE_HANGUP"
	if mode := os.Getenv(setting); mode != "" {
		runHangupServer(t, mode == "ignored")
		return
	}
	for _, mode := range []string{"normal", "ignored"} {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDecisionServe_Hangup_RespectsStartupSetting$")
		cmd.Env = append(os.Environ(), setting+"="+mode)
		output, err := cmd.CombinedOutput()
		cancel()
		require.NoError(t, err, "%s: %s", mode, output)
	}
}

func runHangupServer(t *testing.T, ignored bool) {
	if ignored {
		signal.Ignore(syscall.SIGHUP)
	} else if signal.Ignored(syscall.SIGHUP) {
		normal := make(chan os.Signal, 1)
		signal.Notify(normal, syscall.SIGHUP)
		defer signal.Stop(normal)
	}
	s := newDecisionServer(t, "localhost", &stubDecisionAPI{})
	s.config.Port = "0"
	listener, err := s.Listen()
	require.NoError(t, err)
	store := testSessionFiles(t)
	stop, err := s.publishDecisionInstance(store, listener.Addr())
	require.NoError(t, err)
	r := s.decisionInstance.record
	require.Equal(t, "127.0.0.1", r.Host)
	done := make(chan error, 1)
	go func() {
		err := s.ServeWithGracefulShutdown(listener)
		if closeErr := stop(); err == nil {
			err = closeErr
		}
		done <- err
	}()
	require.True(t, r.live(t.Context()))
	require.Equal(t, ignored, signal.Ignored(syscall.SIGHUP))
	require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGHUP))
	if ignored {
		require.True(t, r.live(t.Context()))
		require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGTERM))
	}
	require.NoError(t, <-done)
	require.NoFileExists(t, filepath.Join(store.dir, r.name()))
}
