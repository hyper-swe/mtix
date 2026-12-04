// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-339: what an idle channel session costs the board database.
package service

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/hyper-swe/mtix/internal/channel"
)

// registrarBackend counts the waiter-row registrations a wait makes; each one
// is an insert and a delete commit on the real store.
type registrarBackend struct {
	*watchBackend
	regs, unregs atomic.Int64
}

func (r *registrarBackend) RegisterInboxWaiter(context.Context, string) func() {
	r.regs.Add(1)
	return func() { r.unregs.Add(1) }
}

type discardAdapter struct{}

func (discardAdapter) Name() string             { return "discard" }
func (discardAdapter) Push(channel.Event) error { return nil }

// An idle channel session (the pump over the policy inbox source) costs the
// same as one idle `mtix inbox --wait`: one entry count, one entry read and one
// waiter registration, however long it idles. The pump used to re-enter the
// wait every 5 s, so the window spans past one such round (MTIX-339).
func TestPump_IdlePolicyChannelSession_CostsOneEntryAndOneRegistration(t *testing.T) {
	if testing.Short() {
		t.Skip("idles past one 5 s pump round")
	}
	rb := &registrarBackend{watchBackend: newWatchBackend()}
	svc := NewInboxService(rb).WithInboxPolicy(eligibleNow())
	src := channel.NewInboxSource(NewPolicyInboxReader(svc), "w")
	ctx, cancel := context.WithTimeout(t.Context(), 5500*time.Millisecond)
	defer cancel()
	channel.Pump(ctx, src, discardAdapter{}, slog.Default())
	assert.Equal(t, 1, rb.listCalls(), "one entry read, no read per pump round")
	assert.Equal(t, 1, rb.countCalls(), "one entry probe, no count per pump round")
	assert.EqualValues(t, 1, rb.regs.Load(), "one waiter registration, not one per pump round")
	assert.EqualValues(t, 1, rb.unregs.Load(), "the registration is removed on exit")
}
