// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/hyper-swe/mtix/internal/model"
)

// Arrival time, display number and adopted UID are replica bookkeeping.
// An event's author and payload remain immutable across synchronization.
func sameInboxContent(a, b inboxJournalEvent) bool {
	if a.EventID != b.EventID || a.Author != b.Author {
		return false
	}
	if a.Payload == b.Payload {
		return json.Valid([]byte(a.Payload))
	}
	left, leftErr := canonicalInboxPayload(a.Payload)
	right, rightErr := canonicalInboxPayload(b.Payload)
	return leftErr == nil && rightErr == nil && bytes.Equal(left, right) && equivalentInboxDecision(a, b)
}

// JSON object equality can collapse an invalid surrogate into U+FFFD, or
// discard an oversized shadowed member. Require the same A1 ingest digest.
func equivalentInboxDecision(a, b inboxJournalEvent) bool {
	left, ok := a.decisionMember()
	right, other := b.decisionMember()
	if !ok || !other {
		return ok == other
	}
	if bytes.Equal(left, right) {
		return true
	}
	first, leftErr := model.DecodeDecision(left, a.Author, false)
	second, rightErr := model.DecodeDecision(right, b.Author, false)
	return (leftErr == nil) == (rightErr == nil) && first.PayloadSHA256 != "" && first.PayloadSHA256 == second.PayloadSHA256
}

// decisionMember follows the projector's case-sensitive envelope lookup.
func (e inboxJournalEvent) decisionMember() (json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(e.Payload), &fields); err != nil {
		return nil, false
	}
	raw, ok := fields["decision"]
	return raw, ok
}

func retainedInboxIDs(j *InboxJournal) (string, error) {
	var ids []string
	if j != nil {
		for _, event := range j.Events {
			ids = append(ids, event.EventID)
		}
	}
	return hexIDList(ids)
}

// Preserve integer precision: unknown payload fields are immutable content too.
func canonicalInboxPayload(raw string) ([]byte, error) {
	if !json.Valid([]byte(raw)) {
		return nil, fmt.Errorf("invalid inbox payload JSON")
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}
