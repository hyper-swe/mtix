// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// quarantineListPage is how many quarantine rows ListQuarantined reads per
// query.
const quarantineListPage = sqlite.QuarantineAcknowledgementPageSize

// QuarantinedEvent is one event held in the local quarantine
// (sync_quarantine) as `mtix sync quarantine list` shows it: a pulled event
// (MTIX-95.11), an own event push holds (source push, MTIX-95.12) or a
// record relay ingest skipped (source relay, MTIX-268). It
// carries the event's id, node, op and Lamport clock (read from the raw
// event), the pass that first quarantined it, why, how many attempts
// failed, when it was first seen and last attempted, and the version of
// mtix that first quarantined it. Author is who wrote the event, for display:
// see quarantineAuthor.
type QuarantinedEvent struct {
	EventID         string                     `json:"event_id"`
	Handle          string                     `json:"handle"`
	EventIDSHA256   string                     `json:"event_id_sha256"`
	NodeID          string                     `json:"node_id"`
	OpType          string                     `json:"op_type"`
	Author          string                     `json:"author"`
	LamportClock    int64                      `json:"lamport_clock"`
	Source          string                     `json:"source"`
	Reason          string                     `json:"reason"`
	Attempts        int                        `json:"attempts"`
	FirstSeen       string                     `json:"first_seen"`
	LastAttempt     string                     `json:"last_attempt"`
	CLIVersion      string                     `json:"cli_version"`
	Acknowledgement *QuarantineAcknowledgement `json:"acknowledgement,omitempty"`
	// Relay is set on a row with source "relay" (MTIX-268).
	Relay *RelayQuarantined `json:"relay,omitempty"`
}

// unknownAuthor is shown for an event that names no readable author.
const unknownAuthor = "unknown"

// quarantineAuthor returns who wrote the retained event raw, for display
// (MTIX-112.17.16.55). The author is foreign input no check may have passed, so
// format.SafeText escapes what could act on a terminal. It is no proof of who
// wrote the event.
func quarantineAuthor(raw []byte) string {
	var e struct {
		AuthorID string `json:"author_id"`
	}
	if json.Unmarshal(raw, &e) != nil || strings.TrimSpace(e.AuthorID) == "" {
		return unknownAuthor
	}
	return format.SafeText(e.AuthorID)
}

// ListQuarantined returns every quarantined event, held push events
// included, in Lamport clock order, then event id, for `mtix sync
// quarantine list` (MTIX-95.11, MTIX-95.12). It only reads: it never retries, removes or rewrites a
// row, and it contacts no hub. An empty quarantine is an empty, non-nil
// slice.
func (s *SyncService) ListQuarantined(ctx context.Context) ([]QuarantinedEvent, error) {
	events, err := s.listQuarantined(ctx, QuarantineHandleLen)
	if err != nil {
		return nil, err
	}
	// MTIX-268: records relay ingest skipped come after the hub rows.
	relay, err := s.relayQuarantined(ctx)
	if err != nil {
		return nil, err
	}
	return append(events, relay...), nil
}

// listQuarantined is ListQuarantined with a settable handle base length, so a
// test can force handle collisions that a 12-character base makes impractical.
func (s *SyncService) listQuarantined(ctx context.Context, handleBase int) ([]QuarantinedEvent, error) {
	out := []QuarantinedEvent{}
	var after *sqlite.QuarantineKey
	for {
		page, err := s.store.QuarantinePage(ctx, after, quarantineListPage)
		if err != nil {
			return nil, fmt.Errorf("list quarantined events: %w", err)
		}
		if len(page) == 0 {
			ids := make([]string, len(out))
			for i := range out {
				ids[i] = out[i].EventID
			}
			for i, h := range quarantineHandles(ids, handleBase) {
				out[i].Handle = h
			}
			return out, nil
		}
		acks, err := s.store.QuarantineAcknowledgementsFor(ctx, page)
		if err != nil {
			return nil, fmt.Errorf("list quarantine acknowledgements: %w", err)
		}
		for _, q := range page {
			var receipt *QuarantineAcknowledgement
			if ack, ok := acks[q.EventID]; ok {
				converted := quarantineAcknowledgementOutput(ack)
				receipt = &converted
			}
			out = append(out, QuarantinedEvent{
				EventID: q.EventID, EventIDSHA256: QuarantineHandleFull(q.EventID),
				NodeID: q.NodeID, OpType: q.OpType, Author: quarantineAuthor([]byte(q.RawEvent)), LamportClock: q.Lamport,
				Source: q.Source, Reason: q.Reason, Attempts: q.Attempts,
				FirstSeen: q.FirstSeen, LastAttempt: q.LastAttempt, CLIVersion: q.CLIVersion,
				Acknowledgement: receipt,
			})
		}
		last := page[len(page)-1]
		after = &sqlite.QuarantineKey{Lamport: last.Lamport, EventID: last.EventID}
	}
}
