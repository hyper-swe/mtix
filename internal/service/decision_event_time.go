// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import "time"

// DecisionEventTime is the time carried by a UUIDv7 event id, or nil when the
// id is not a v7 id. It is display data only: event ids are chosen by clients
// (ADR-008 note on raised_at).
func DecisionEventTime(id string) *time.Time { return decisionEventTime(id) }
