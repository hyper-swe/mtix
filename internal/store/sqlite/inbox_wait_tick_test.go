// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-339: the idle tick schedule of a parked wait.
package sqlite

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestNextInboxWaitTick_Sequence_DoublesToCap(t *testing.T) {
	tests := []struct {
		name string
		in   time.Duration
		want time.Duration
	}{
		{"zero rises to the minimum", 0, InboxWaitTickFirst},
		{"minimum doubles", InboxWaitTickFirst, 500 * time.Millisecond},
		{"500 ms doubles to the cap", 500 * time.Millisecond, InboxWaitTickMax},
		{"cap holds", InboxWaitTickMax, InboxWaitTickMax},
		{"above the cap is clamped", 10 * time.Second, InboxWaitTickMax},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, NextInboxWaitTick(tt.in))
		})
	}
	assert.Less(t, InboxWaitTickMax, 2*time.Second, "the cap keeps the wake inside the documented bound")
}
