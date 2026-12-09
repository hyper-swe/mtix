// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

// ErrAutoImportLockBusy means sync ownership stayed busy throughout the short
// FR-15.2 import retry. The caller may read the cache but cannot claim freshness.
var ErrAutoImportLockBusy = errors.New("auto-import sync lock busy")

// Tune the bounded startup retry here; all service instances share the policy,
// while clock and sleep dependencies remain local to each instance.
const (
	autoImportLockRetryBudget   = 500 * time.Millisecond
	autoImportLockRetryInterval = 25 * time.Millisecond
)

// acquireAutoImportLock retries only native contention (FR-15.2, MTIX-149).
// Scheduled time is counted as well as elapsed time: even a frozen or backwards
// injected clock cannot cause an unbounded loop. Cancellation interrupts waits.
func (s *SyncService) acquireAutoImportLock(ctx context.Context, dir string) (*os.File, error) {
	return s.acquireLockWithin(ctx, dir, autoImportLockRetryBudget, ErrAutoImportLockBusy, "auto-import ownership")
}

// acquireLockWithin is the bounded exclusive-lock retry shared by the
// automatic import and the explicit rewrite (MTIX-342): it waits at most
// budget for native contention, wraps busy with the last lock error when the
// budget is spent, and prefixes every other error with label.
func (s *SyncService) acquireLockWithin(ctx context.Context, dir string, budget time.Duration, busy error, label string) (*os.File, error) {
	return s.acquireWithin(ctx, budget, busy, label, func() (*os.File, error) { return s.acquireLock(dir, lockExclusive) })
}

// acquireWithin is acquireLockWithin for any lock: try makes one non-blocking
// attempt (MTIX-130.20.5 retries the export pass lock the same way).
func (s *SyncService) acquireWithin(ctx context.Context, budget time.Duration, busy error, label string, try func() (*os.File, error)) (*os.File, error) {
	retryClock := s.clock
	if s.retryClock != nil {
		retryClock = s.retryClock
	}
	start := retryClock()
	remaining := budget
	for {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("%s: %w", label, err)
		}
		lock, err := try()
		if err == nil {
			return lock, nil
		}
		if !isSyncLockContention(err) {
			return nil, fmt.Errorf("%s: %w", label, err)
		}
		remaining = min(remaining, budget-retryClock().Sub(start))
		if remaining <= 0 {
			return nil, fmt.Errorf("%s: %w: %w", label, busy, err)
		}
		delay := min(remaining, autoImportLockRetryInterval)
		if err := s.retrySleep(ctx, delay); err != nil {
			return nil, fmt.Errorf("%s retry: %w", label, err)
		}
		remaining -= delay
	}
}

func waitAutoImportRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
