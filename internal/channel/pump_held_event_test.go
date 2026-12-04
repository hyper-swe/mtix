// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-339.1: a channel session that holds an unacked event parks, it does not
// re-enter the inbox wait in a tight loop.
package channel

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// spinLimit stops a test whose pump spins: past it the fake cancels the session.
const spinLimit = 200

// levelReader models the inbox wait of the store: level-triggered, so it returns
// at once while the (unacked) inbox holds an event that qualifies, and blocks
// until a new event or ctx cancellation otherwise. InboxWait qualifies any
// event; InboxWaitAfter only an event past its seq. Each call is one full read.
type levelReader struct {
	mu      sync.Mutex
	events  []sqlite.InboxEvent
	changed chan struct{}
	reads   atomic.Int64
	cancel  context.CancelFunc
}

func newLevelReader(cancel context.CancelFunc) *levelReader {
	return &levelReader{changed: make(chan struct{}), cancel: cancel}
}

func (r *levelReader) add(e sqlite.InboxEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
	close(r.changed)
	r.changed = make(chan struct{})
}

func (r *levelReader) wait(ctx context.Context, after int64) ([]sqlite.InboxEvent, error) {
	for {
		if r.reads.Add(1) > spinLimit {
			r.cancel() // a spinning pump ends the test instead of hanging it
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r.mu.Lock()
		ready := false
		for _, e := range r.events {
			ready = ready || e.Seq > after
		}
		out := append([]sqlite.InboxEvent(nil), r.events...)
		changed := r.changed
		r.mu.Unlock()
		if ready {
			return out, nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (r *levelReader) InboxWait(ctx context.Context, _ string, _ time.Duration) ([]sqlite.InboxEvent, error) {
	return r.wait(ctx, 0)
}

func (r *levelReader) InboxWaitAfter(ctx context.Context, _ string, after int64, _ time.Duration) ([]sqlite.InboxEvent, error) {
	return r.wait(ctx, after)
}

// countingSource counts Source.Next rounds.
type countingSource struct {
	Source
	rounds atomic.Int64
}

func (c *countingSource) Next(ctx context.Context, wait time.Duration) ([]Event, error) {
	c.rounds.Add(1)
	return c.Source.Next(ctx, wait)
}

// A channel session whose inbox holds one delivered-but-unacked event costs one
// Next round and a bounded number of full reads over a minute of fake time, and a
// NEW event is still pushed at once while the old one stays held (MTIX-339.1).
func TestPump_UnackedEventHeld_ParksAndStillDeliversNewEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		rd := newLevelReader(cancel)
		rd.add(sqlite.InboxEvent{Seq: 1, NodeID: "P-1", Author: "a", Body: "held"})
		src := &countingSource{Source: NewInboxSource(rd, "w")}
		ad := &recordingAdapter{}
		done := make(chan struct{})
		go func() { Pump(ctx, src, ad, slog.Default()); close(done) }()

		time.Sleep(time.Minute)
		synctest.Wait()
		require.Len(t, ad.events(), 1, "the held event is pushed once")
		assert.EqualValues(t, 2, src.rounds.Load(), "one round that yields it, one that parks")
		assert.LessOrEqual(t, rd.reads.Load(), int64(2), "no full read per round while the event stays unacked")

		before := time.Now()
		rd.add(sqlite.InboxEvent{Seq: 2, NodeID: "P-2", Author: "b", Body: "new"})
		synctest.Wait()
		require.Len(t, ad.events(), 2, "a new event is pushed while the old one is still held")
		assert.Equal(t, int64(2), ad.events()[1].Seq)
		assert.Equal(t, before, time.Now(), "pushed promptly, no timer in the way")
		assert.LessOrEqual(t, rd.reads.Load(), int64(4), "the new event costs one wake, not a loop")

		cancel()
		<-done
	})
}

// plainReader is a reader without the after capability, honouring ctx.
type plainReader struct{ block chan struct{} }

func (p plainReader) InboxWait(ctx context.Context, _ string, _ time.Duration) ([]sqlite.InboxEvent, error) {
	select {
	case <-p.block:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// The Source contract: Next returns promptly when its context is cancelled, so
// the pump, which holds one unbounded wait, shuts down at once (MTIX-339.1,
// MTIX-339 review S3). Pinned for the real InboxSource over each reader kind.
func TestPump_InboxSource_ReturnsPromptlyOnCancel(t *testing.T) {
	tests := []struct {
		name   string
		reader func(context.CancelFunc) InboxReader
	}{
		{"after-capable reader", func(c context.CancelFunc) InboxReader { return newLevelReader(c) }},
		{"plain reader", func(context.CancelFunc) InboxReader { return plainReader{block: make(chan struct{})} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			src := NewInboxSource(tt.reader(cancel), "w")
			nextDone := make(chan error, 1)
			go func() { _, err := src.Next(ctx, pumpWait); nextDone <- err }()
			time.Sleep(50 * time.Millisecond)
			cancel()
			select {
			case err := <-nextDone:
				require.ErrorIs(t, err, context.Canceled)
			case <-time.After(channelCompletionHangBound):
				t.Fatal("Next did not return after its context was cancelled")
			}
			pumped := make(chan struct{})
			pctx, pcancel := context.WithCancel(t.Context())
			go func() {
				Pump(pctx, NewInboxSource(tt.reader(pcancel), "w"), &recordingAdapter{}, slog.Default())
				close(pumped)
			}()
			time.Sleep(50 * time.Millisecond)
			pcancel()
			select {
			case <-pumped:
			case <-time.After(channelCompletionHangBound):
				t.Fatal("Pump did not stop after its context was cancelled")
			}
		})
	}
}
