// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrPublishBusy reports that another publisher holds the per-store
// publish lock (FR-21 §6.2a item 7). It is not a conflict and not a
// failure of the store: the holder is publishing, and the next tick
// carries on.
var ErrPublishBusy = errors.New("relay publish lock is held by another publisher (the daemon or another mtix command); nothing was published, retry on the next tick")

// PublishLock takes the per-store publish lock without blocking and
// returns its release. A holder elsewhere is reported as ErrPublishBusy.
type PublishLock func() (release func() error, err error)

const (
	// defaultLockWait bounds how long an operator-facing entry point
	// waits for the holder to finish a batch.
	defaultLockWait = 5 * time.Second
	lockPollEvery   = 20 * time.Millisecond
)

// NewProcessLock returns an in-process PublishLock backed by its own
// mutex (FR-21 §6.2a item 7). Publishers that must exclude each other
// inside one process share one value; it holds no package state, so a
// caller that wants isolation simply builds another. Production wires
// the cross-process file lock instead.
func NewProcessLock() PublishLock {
	var mu sync.Mutex
	return func() (func() error, error) {
		if !mu.TryLock() {
			return nil, ErrPublishBusy
		}
		return func() error { mu.Unlock(); return nil }, nil
	}
}

// lockStore takes the publish lock, waiting up to wait for a holder to
// finish. The wait is a bounded number of polls (wait / lockPollEvery),
// so no wall clock is read here; a zero wait is exactly one try. It
// never returns success without the lock.
func (p *Publisher) lockStore(ctx context.Context, wait time.Duration) (func(), error) {
	polls := int(wait / lockPollEvery)
	for i := 0; ; i++ {
		release, err := p.cfg.Lock()
		if err == nil {
			return func() {
				if relErr := release(); relErr != nil {
					p.log.Warn("relay publish lock release failed", "error", relErr)
				}
			}, nil
		}
		if !errors.Is(err, ErrPublishBusy) {
			return nil, fmt.Errorf("take the relay publish lock: %w", err)
		}
		if i >= polls {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for the relay publish lock: %w", ctx.Err())
		case <-time.After(lockPollEvery):
		}
	}
}

// waitFor is the configured bounded wait.
func (p *Publisher) waitFor() time.Duration {
	if p.cfg.LockWait > 0 {
		return p.cfg.LockWait
	}
	return defaultLockWait
}
