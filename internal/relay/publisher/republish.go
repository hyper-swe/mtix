// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/hyper-swe/mtix/internal/relay/segment"
)

// RepublishFrom re-emits this peer's events from an earlier relay
// sequence, returning how many were re-sent (FR-21 §6.8).
//
// It is the operator's gap repair after a reader condemned a sealed
// segment. The events are the SAME events — what changed is that a
// reader lost them — so they go out under fresh relay sequences in
// fresh segments, never reusing a consumed position and never touching
// a file that already exists. The duplicates are absorbed on arrival,
// which is what makes the repair safe to run more than once.
//
// The publisher epoch does not move. Bumping it would tell every reader
// a restore had happened when none had, and send them through a
// recovery they do not need.
func (p *Publisher) RepublishFrom(ctx context.Context, fromRS uint64) (int, error) {
	if fromRS == 0 {
		return 0, fmt.Errorf("republish: relay sequence 0 is not a position")
	}
	release, lockErr := p.lockStore(ctx, p.waitFor())
	if lockErr != nil {
		return 0, lockErr
	}
	defer release()
	// The tail this peer already published is what the repair re-sends,
	// so the §5.7 startup check has nothing left to tell us.
	p.verified = true
	// A release run a kill left on the medium and not committed is adopted
	// first (§6.2a). The floor reaches down to the lowest journal position
	// published at or after fromRS, which can be that run's, and rewinding
	// would otherwise return its rows to held while their records stay on
	// the medium ahead of the store.
	if _, err := p.publishLocked(ctx, false); err != nil {
		return 0, err
	}
	floor, err := p.journalFloorForRS(ctx, fromRS)
	if err != nil {
		return 0, err
	}
	if err := p.cfg.Journal.RepublishRelayFrom(ctx, floor); err != nil {
		return 0, err
	}
	// §6.8 re-emits into FRESH segments: every existing file stays
	// byte-identical, so a reader that already read one sees no change
	// under it while the repair arrives alongside.
	p.forceRotate = true
	return p.publishLocked(ctx, false)
}

// floorLookupBatch bounds how many event ids one journal lookup binds, so a
// long medium never exceeds the store's parameter limit.
const floorLookupBatch = 500

// journalFloorForRS finds the journal position just before the lowest
// journal position of every event this peer published at or after fromRS.
//
// The floor is the lowest position of ALL of them, not of the one at
// fromRS: a held row is released after rows with higher journal positions
// (FR-21 §6.2), so an event published later can sit lower in the journal
// than the one at fromRS, and a floor taken from fromRS alone would skip it
// (a reader repaired from fromRS would never get it again).
//
// The mapping is recovered from the medium rather than stored, because
// the medium is where it is authoritative: the records at and after that
// relay sequence name the events, and the journal names where each sits.
// Refusing when the record at fromRS cannot be found, or its event is no
// longer in the journal, is deliberate — a guessed floor either re-sends
// nothing useful or re-sends the whole history. A later event that has left
// the journal is skipped: there is nothing to re-send for it.
func (p *Publisher) journalFloorForRS(ctx context.Context, fromRS uint64) (int64, error) {
	ids, anchor, err := p.eventsPublishedFrom(fromRS)
	if err != nil {
		return 0, err
	}
	lowest, anchored := int64(0), false
	for start := 0; start < len(ids); start += floorLookupBatch {
		seqs, lookupErr := p.cfg.Journal.LookupRelayJournalSeqs(ctx, ids[start:min(start+floorLookupBatch, len(ids))])
		if lookupErr != nil {
			return 0, lookupErr
		}
		for id, seq := range seqs {
			if lowest == 0 || seq < lowest {
				lowest = seq
			}
			anchored = anchored || id == anchor
		}
	}
	if !anchored {
		return 0, fmt.Errorf("republish: the event published at rs %d is no longer in the journal", fromRS)
	}
	return lowest - 1, nil
}

// recordEventID reads the event id a record's payload carries.
func recordEventID(payload []byte) (string, bool) {
	var e struct {
		EventID string `json:"event_id"`
	}
	if err := json.Unmarshal(payload, &e); err != nil || e.EventID == "" {
		return "", false
	}
	return e.EventID, true
}

// eventsPublishedFrom lists the event ids of this peer's records at relay
// sequence fromRS or later, and the id of the record at fromRS itself. It
// refuses when there is no record at fromRS, or that record carries no event
// id; a later record that carries none is skipped.
func (p *Publisher) eventsPublishedFrom(fromRS uint64) (ids []string, anchor string, err error) {
	segs, _, err := segment.ListSegments(p.cfg.SegmentsDir)
	if err != nil {
		return nil, "", err
	}
	c := &eventCollector{fromRS: fromRS, seen: make(map[string]bool)}
	for i, file := range segs {
		res, scanErr := segment.ScanFile(file.Path, segment.ScanOptions{
			Sealed:       i < len(segs)-1,
			Key:          p.cfg.Key,
			ExpectPeerID: p.cfg.PeerID,
		})
		if scanErr != nil {
			continue
		}
		for _, rec := range res.Records {
			if err := c.add(rec); err != nil {
				return nil, "", err
			}
		}
	}
	if c.anchor == "" {
		return nil, "", fmt.Errorf("republish: no record at rs %d in this peer's segments", fromRS)
	}
	return c.ids, c.anchor, nil
}

// eventCollector gathers the event ids of the records at relay sequence
// fromRS or later, each once, and the id of the record at fromRS.
type eventCollector struct {
	fromRS uint64
	seen   map[string]bool
	ids    []string
	anchor string
}

// add takes one record in.
func (c *eventCollector) add(rec segment.Record) error {
	if rec.RS < c.fromRS {
		return nil
	}
	id, ok := recordEventID(rec.Payload)
	if !ok {
		if rec.RS == c.fromRS {
			return fmt.Errorf("republish: the record at rs %d carries no event id", c.fromRS)
		}
		return nil
	}
	if rec.RS == c.fromRS {
		c.anchor = id
	}
	if !c.seen[id] {
		c.seen[id] = true
		c.ids = append(c.ids, id)
	}
	return nil
}
