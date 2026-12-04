// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// InboxAckStore persists selective inbox acknowledgements per FR-19.5.
// It deliberately excludes inbox reads and broader store capabilities.
type InboxAckStore interface {
	InboxAck(context.Context, string, int64) error
}

// InboxService owns durable list/wait reads and selective acknowledgements
// without inventing domain broadcasts (FR-19.4/FR-19.5, Commandment 7).
type InboxService struct {
	store    InboxAckStore
	reader   InboxReadStore
	counter  InboxCountStore
	changes  sqlite.InboxChangeStore // cheap change token for parked waits; nil counts every tick (MTIX-326)
	history  InboxHistoryStore
	wakeAcks WakeAckPublisher
	reeval   WakeReevaluator
	logger   *slog.Logger // re-evaluation failures; nil uses the default logger (MTIX-130.14)
	policy   InboxPolicy

	waitClock func() time.Time // wall clock for the wait timeout; nil uses the system clock (MTIX-245)
	waitMono  func() time.Time // monotonic clock for the wait timeout and floor; nil uses time.Now (MTIX-245)
	waitFloor time.Duration    // safety-read floor for an unchanged wait; zero uses inboxSafetyFloor (MTIX-326)

	onWaitTick func(time.Duration) // test seam: called with every tick the park sets on its ticker (MTIX-339)
}

// InboxEvent is the per-agent event contract per FR-19.4, with unchanged JSON.
type InboxEvent sqlite.InboxEvent

// InboxReadStore supplies durable list/wait capabilities to the owning service.
type InboxReadStore interface {
	InboxList(context.Context, string) ([]sqlite.InboxEvent, error)
	InboxWait(context.Context, string, time.Duration) ([]sqlite.InboxEvent, error)
}

// InboxWaiterRegistrar is the optional store capability that records a live wait,
// so an agent shows as parked for the whole of a policy-applying wait
// (MTIX-112.3). The sqlite store provides it.
type InboxWaiterRegistrar interface {
	RegisterInboxWaiter(ctx context.Context, agent string) func()
}

// WithLogger sets the logger for re-evaluation failures (MTIX-130.14).
func (s *InboxService) WithLogger(l *slog.Logger) *InboxService {
	s.logger = l
	return s
}

// WithWakeReevaluator injects the held-wake re-evaluator run after a successful inbox call.
func (s *InboxService) WithWakeReevaluator(r WakeReevaluator) *InboxService {
	s.reeval = r
	return s
}

// NewInboxService injects the durable selective acknowledgement backend (FR-19.5).
func NewInboxService(st InboxAckStore) *InboxService {
	reader, _ := st.(InboxReadStore)
	return NewInboxServiceWithReads(st, reader)
}

// NewInboxServiceWithReads injects separate durable read/ack capabilities per
// FR-19.4/FR-19.5, preserving ack-only backends and selective acknowledgement.
func NewInboxServiceWithReads(st InboxAckStore, reader InboxReadStore) *InboxService {
	return NewInboxServiceWithWakeAcks(st, reader, defaultWakeAckPublisher(st))
}

// InboxAck acknowledges only the requested event, preserving backend validation,
// idempotency and cancellation errors through wrapping (FR-19.5).
func (s *InboxService) InboxAck(ctx context.Context, agent string, seq int64) error {
	if err := s.acknowledgeWithWake(ctx, agent, seq, false, func() error { return s.store.InboxAck(ctx, agent, seq) }); err != nil {
		return wrapAPIOperation(fmt.Sprintf("ack inbox event %d for %s", seq, agent), err)
	}
	notifyReevaluator(ctx, s.logger, s.reeval, agent, "inbox ack")
	return nil
}

// InboxList retrieves addressed events in durable order per FR-19.4.
func (s *InboxService) InboxList(ctx context.Context, agent string) ([]InboxEvent, error) {
	if s.reader == nil {
		return nil, wrapAPIOperation("list inbox", model.ErrInvalidInput)
	}
	events, err := s.reader.InboxList(ctx, agent)
	if err != nil {
		return nil, wrapAPIOperation("list inbox", err)
	}
	notifyReevaluator(ctx, s.logger, s.reeval, agent, "inbox list")
	return inboxEvents(events), nil
}

// InboxWait reads pending events under caller context (FR-19.5), even if the
// initial lookup outlasts the local timeout. After an empty lookup, waiting for
// new events uses the remaining positive timeout budget measured from entry.
// Zero has no timeout; negative durations are invalid. Caller cancellation
// and backend failures propagate through the error chain.
func (s *InboxService) InboxWait(ctx context.Context, agent string, timeout time.Duration) ([]InboxEvent, error) {
	if s.reader == nil {
		return nil, wrapAPIOperation("wait inbox", model.ErrInvalidInput)
	}
	events, err := s.reader.InboxWait(ctx, agent, timeout)
	if err != nil {
		return nil, wrapAPIOperation("wait inbox", err)
	}
	notifyReevaluator(ctx, s.logger, s.reeval, agent, "inbox wait")
	return inboxEvents(events), nil
}

func inboxEvents(events []sqlite.InboxEvent) []InboxEvent {
	if events == nil {
		return nil
	}
	out := make([]InboxEvent, len(events))
	for i, event := range events {
		out[i] = InboxEvent(event)
	}
	return out
}
