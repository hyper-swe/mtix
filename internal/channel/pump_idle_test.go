// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-339: an idle channel session holds one wait, it does not re-enter the
// source on a timer.
package channel

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lapsingSource models a source whose bounded wait lapses: a Next with a
// positive wait returns empty at once, as an InboxWait that timed out does. A
// zero wait blocks until ctx is done. After three calls it blocks whatever the
// wait, so a pump that re-enters on a timer cannot spin the test.
type lapsingSource struct {
	mu     sync.Mutex
	waits  []time.Duration
	parked chan struct{}
	once   sync.Once
}

func (s *lapsingSource) Next(ctx context.Context, wait time.Duration) ([]Event, error) {
	s.mu.Lock()
	s.waits = append(s.waits, wait)
	n := len(s.waits)
	s.mu.Unlock()
	if wait > 0 && n < 3 {
		return nil, nil
	}
	s.once.Do(func() { close(s.parked) })
	<-ctx.Done()
	return nil, ctx.Err()
}

func (s *lapsingSource) seenWaits() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Duration(nil), s.waits...)
}

// An idle session costs the source one entry, not one per few seconds: the
// pump asks for an unbounded wait (zero) once and the source blocks on ctx
// (MTIX-339). Each re-entry of the inbox source is a count, a full read and
// two waiter-row commits.
func TestPump_IdleSource_HoldsOneUnboundedWait(t *testing.T) {
	src := &lapsingSource{parked: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { Pump(ctx, src, &recordingAdapter{}, slog.Default()); close(done) }()
	select {
	case <-src.parked:
	case <-time.After(channelCompletionHangBound):
		t.Fatal("the source never blocked")
	}
	assert.Equal(t, []time.Duration{0}, src.seenWaits(), "one unbounded wait, no re-entry")
	cancel()
	select {
	case <-done:
	case <-time.After(channelCompletionHangBound):
		t.Fatal("pump did not stop on ctx cancel")
	}
	require.Len(t, src.seenWaits(), 1)
}
