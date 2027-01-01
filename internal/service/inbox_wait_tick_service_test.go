// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-339: which waits may back their tick off.
package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// A wait that holds events keeps the minimum tick: its 2 s full-read floor is
// measured in ticks and eligibility moves outside the database (MTIX-245).
func TestIdleTick_Conditions_MinimumWhenHeldOrNoToken(t *testing.T) {
	tests := []struct {
		name string
		last waitProbe
		cur  time.Duration
		want time.Duration
	}{
		{"empty with token backs off", waitProbe{tokOK: true}, 250 * time.Millisecond, 500 * time.Millisecond},
		{"empty with token stops at the cap", waitProbe{tokOK: true}, time.Second, time.Second},
		{"held events keep the minimum", waitProbe{tokOK: true, pending: 1}, 500 * time.Millisecond, sqlite.InboxWaitTickFirst},
		{"no token keeps the minimum", waitProbe{}, 500 * time.Millisecond, sqlite.InboxWaitTickFirst},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, idleTick(tt.last, tt.cur))
		})
	}
}
