// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// inboxReadPollInterval is the first tick of a policy-applying wait; an idle
// wait backs off from it to sqlite.InboxWaitTickMax (MTIX-339).
const inboxReadPollInterval = sqlite.InboxWaitTickMin

func emptyInboxResult() InboxResult {
	return InboxResult{Events: []InboxEvent{}, Held: InboxHeld{Reasons: []string{}}}
}

// InboxReadWait blocks until the wake policy allows at least one unacknowledged
// event for agent or the timeout ends (ADR-007 A12, FR-19.4). The wait is
// level-triggered: every unacknowledged eligible event counts, with no
// high-water edge, so an event returned before and left unacked ends the wait
// again. An empty timeout returns the last held count, not an error. Zero
// timeout waits until an event or caller cancellation; negative is invalid.
func (s *InboxService) InboxReadWait(ctx context.Context, agent string, timeout time.Duration, opt InboxReadOptions) (InboxResult, error) {
	if s.reader == nil || timeout < 0 {
		return InboxResult{}, wrapAPIOperation("wait inbox", model.ErrInvalidInput)
	}
	if s.policy.Eligibility == nil {
		return s.waitUnpolicied(ctx, agent, timeout) // no policy: the store's own wait
	}
	defer s.registerParked(ctx, agent)() // parked for the whole policy wait, removed on every exit (MTIX-112.3)
	return s.InboxReadUntil(ctx, agent, timeout, opt, func(res InboxResult) bool {
		return len(res.Events) > 0 || len(res.HeldEvents) > 0
	})
}

// InboxReadUntil is the parked wait loop shared by the policy wait and the
// Claude hook waiter (MTIX-328, FR-19.4): it reads, asks done whether the result ends
// the wait, and otherwise parks on the change token (see parkUntilChange)
// instead of re-reading every tick. The timeout is measured from entry (0 = no
// limit); an expired wait returns the last result with a nil error and the
// caller's cancellation is an error.
func (s *InboxService) InboxReadUntil(ctx context.Context, agent string, timeout time.Duration, opt InboxReadOptions, done func(InboxResult) bool) (InboxResult, error) {
	waitCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	ticker := time.NewTicker(inboxReadPollInterval)
	defer ticker.Stop()
	win := s.openWaitWindow(timeout)
	ws := &waitState{touchedAt: s.monoNow()}
	last := emptyInboxResult()
	for n := 0; ; n++ {
		readCtx := ctx // the first read follows the caller, later ones the wait budget
		if n > 0 {
			readCtx = s.parkedReadCtx(waitCtx, ws)
		}
		probe := s.probeInbox(readCtx, agent, ws)
		res, err := s.InboxRead(readCtx, agent, opt)
		if err != nil {
			return s.waitReadFailed(ctx, waitCtx, last, err)
		}
		last = res
		if done(res) {
			return res, nil
		}
		if fin, werr := s.parkUntilChange(ctx, waitCtx, ticker, agent, probe, win, ws); fin {
			if werr != nil {
				return InboxResult{}, werr
			}
			return res, nil // the wait's own timeout: nothing eligible, held count kept
		}
	}
}

// registerParked records the agent's wait when the reader can (the sqlite
// store); the no-policy path leaves it to the store's own InboxWait, which
// records its own row. The returned func removes exactly this wait's row.
func (s *InboxService) registerParked(ctx context.Context, agent string) func() {
	if r, ok := s.reader.(InboxWaiterRegistrar); ok {
		return r.RegisterInboxWaiter(ctx, agent)
	}
	return func() {}
}

// waitReadFailed maps a failed read: caller cancellation is an error, the wait's
// own timeout hitting mid-read is an empty result that keeps the last held
// count, anything else propagates.
func (s *InboxService) waitReadFailed(ctx, waitCtx context.Context, last InboxResult, err error) (InboxResult, error) {
	if ctx.Err() != nil {
		return InboxResult{}, fmt.Errorf("inbox wait interrupted: %w", ctx.Err())
	}
	if errors.Is(err, context.DeadlineExceeded) && waitCtx.Err() != nil {
		return last, nil
	}
	return InboxResult{}, err
}

// waitUnpolicied is the wait of a service with no wake policy: the store's
// long-poll, unchanged, so callers on boards without a policy see no difference.
func (s *InboxService) waitUnpolicied(ctx context.Context, agent string, timeout time.Duration) (InboxResult, error) {
	events, err := s.InboxWait(ctx, agent, timeout)
	if err != nil {
		return InboxResult{}, err
	}
	res := emptyInboxResult()
	if events != nil {
		res.Events = events
	}
	return res, nil
}

// PolicyInboxReader adapts the policy-applying service to the narrow wait
// reader the channel source uses, so the channel path applies the same policy
// (ADR-007 A12).
type PolicyInboxReader struct{ svc *InboxService }

// NewPolicyInboxReader wraps svc.
func NewPolicyInboxReader(svc *InboxService) *PolicyInboxReader { return &PolicyInboxReader{svc: svc} }

// InboxWait returns only the events the policy allows; held events are dropped.
func (r *PolicyInboxReader) InboxWait(ctx context.Context, agent string, timeout time.Duration) ([]sqlite.InboxEvent, error) {
	res, err := r.svc.InboxReadWait(ctx, agent, timeout, InboxReadOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]sqlite.InboxEvent, len(res.Events))
	for i, e := range res.Events {
		out[i] = sqlite.InboxEvent(e)
	}
	return out, nil
}
