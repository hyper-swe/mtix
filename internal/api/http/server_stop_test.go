// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// lockedWarnings is a warning output that the notice timer writes while the
// test reads it.
type lockedWarnings struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *lockedWarnings) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *lockedWarnings) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

type blockingShutdownAdmin struct {
	AdminWriter
	release chan struct{}
}

func (a blockingShutdownAdmin) Close() error {
	<-a.release
	return nil
}

func TestShutdown_BlockedClose_ReportsWaitWithoutReturning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var stderr lockedWarnings
		release := make(chan struct{})
		s := &Server{
			logger:      slog.New(slog.DiscardHandler),
			warnOut:     &stderr,
			adminWriter: blockingShutdownAdmin{release: release},
		}
		done := make(chan error, 1)
		go func() { done <- s.Shutdown(context.Background()) }()
		synctest.Wait()
		early := stderr.String()
		time.Sleep(11 * time.Second) // virtual time inside synctest
		synctest.Wait()
		waiting := stderr.String()
		returned := len(done)
		close(release)
		require.NoError(t, <-done)
		require.Zero(t, returned)
		require.Empty(t, early)
		require.Contains(t, waiting, "still waiting for the database to close")
	})
}
