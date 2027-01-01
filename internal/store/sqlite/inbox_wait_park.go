// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"log/slog"
	"time"
)

// inboxWaitSafetyFloor is the longest an idle InboxWait goes without a query
// while the change token is unchanged (MTIX-328, FR-19.4, as inboxSafetyFloor
// in the service). A commit that leaves the stat token unchanged is caught by it.
const inboxWaitSafetyFloor = time.Minute

// The tick of a parked wait backs off while nothing changes (MTIX-339, FR-19.4):
// it starts at InboxWaitTickFirst and doubles per unchanged tick up to
// InboxWaitTickMax. The cap is the worst-case added wake latency of a new event,
// so it stays well inside the documented two seconds (a commit is seen within
// InboxWaitTickMax, then one read).
const (
	// InboxWaitTickFirst is the first tick of a parked wait and the tick after any change.
	InboxWaitTickFirst = 250 * time.Millisecond
	// InboxWaitTickMax is the longest tick of an idle parked wait.
	InboxWaitTickMax = time.Second
)

// NextInboxWaitTick returns the tick after one more unchanged tick of length
// cur: double it, never below InboxWaitTickFirst and never above InboxWaitTickMax
// (MTIX-339, FR-19.4).
func NextInboxWaitTick(cur time.Duration) time.Duration {
	return min(max(cur*2, InboxWaitTickFirst), InboxWaitTickMax)
}

// waitPark is the bookkeeping of one parked InboxWait (MTIX-328, FR-19.4): when
// a read last carried the session touch (the lease), whether a token failure
// was already reported, and the token and time of the latest query so the park
// needs no further arguments.
type waitPark struct {
	touchedAt time.Time
	warned    bool
	tok       string    // the change token taken before the latest query
	tokOK     bool      // false when the token could not be read: the wait then reads every tick
	readAt    time.Time // monotonic time the latest query started
}

// waitToken reads the change token; a failed read reports false and the caller
// reads every tick instead. A failure on a live context is logged once
// (MTIX-328, FR-19.4).
func (s *Store) waitToken(ctx context.Context, p *waitPark) (string, bool) {
	tok, err := s.InboxChangeToken(ctx)
	if err == nil {
		return tok, true
	}
	if !p.warned && ctx.Err() == nil {
		p.warned = true
		s.logger.Warn("inbox change token unavailable; the wait reads every tick", slog.Any("error", err))
	}
	return "", false
}

// beginWaitRead takes the change token BEFORE the query, so a commit landing
// between the two shows as a change on the next tick, and stamps the read time
// (MTIX-328, FR-19.4).
func (s *Store) beginWaitRead(ctx context.Context, p *waitPark) {
	p.tok, p.tokOK = s.waitToken(ctx, p)
	p.readAt = s.waitMonoNow()
	if s.onWaitRead != nil {
		s.onWaitRead()
	}
}

// waitReadCtx is the context of a re-read while parked (MTIX-328, FR-19.4). A
// re-read is the wait's bookkeeping, not a session sign of life: it carries no
// session touch, so it commits nothing and does not move the change token of
// every other waiter. The lease is kept by one touching read at most every
// InboxReadThrottle.
func (s *Store) waitReadCtx(ctx context.Context, p *waitPark) context.Context {
	now := s.waitMonoNow()
	if now.Sub(p.touchedAt) >= InboxReadThrottle {
		p.touchedAt = now
		return ctx
	}
	return context.WithValue(ctx, sessionTouchKey{}, SessionTouch{})
}

// waitSafety is the safety-read floor; a test may shorten it.
func (s *Store) waitSafety() time.Duration {
	if s.waitFloor > 0 {
		return s.waitFloor
	}
	return inboxWaitSafetyFloor
}

// setWaitTick restarts the park ticker at d and tells the test seam (MTIX-339).
func (s *Store) setWaitTick(ticker *time.Ticker, d time.Duration) {
	ticker.Reset(d)
	if s.onWaitTick != nil {
		s.onWaitTick(d)
	}
}

// parkUntilMoved sleeps tick by tick until the token differs from the one taken
// before the latest query (p.tok) or the safety floor since p.readAt has passed
// (MTIX-328, FR-19.4). While the token is unchanged a tick runs no query. It
// returns true when the wait's own window is spent. While the token stays
// unchanged the ticker backs off from InboxWaitTickFirst to InboxWaitTickMax
// (MTIX-339); a re-read restarts it at the minimum.
func (s *Store) parkUntilMoved(ctx context.Context, ticker *time.Ticker, win waitWindow, p *waitPark) (spent bool, err error) {
	step := InboxWaitTickFirst
	s.setWaitTick(ticker, step)
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-ticker.C:
		}
		mono := s.waitMonoNow()
		if win.spent(s.waitNow(), mono) {
			return true, nil // timeout on either clock, also after a system sleep (MTIX-245)
		}
		if !p.tokOK || mono.Sub(p.readAt) >= s.waitSafety() {
			return false, nil
		}
		if cur, ok := s.waitToken(ctx, p); !ok || cur != p.tok {
			return false, nil
		}
		step = NextInboxWaitTick(step) // unchanged: tick less often
		s.setWaitTick(ticker, step)
	}
}
