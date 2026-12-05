// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hyper-swe/mtix/internal/relay/segment"
)

// The helpers of the FR-21 §5.7 tail check (Publisher.verifyTail in
// publisher.go), moved here unchanged so publisher.go stays within the file
// limit (MTIX-112.17.16.37.2, design r3 section 6).

// journalWitness reads the two facts an attestation is bound to.
func (p *Publisher) journalWitness(ctx context.Context) (gen, tail int64, err error) {
	if gen, err = p.cfg.Journal.JournalGeneration(ctx); err != nil {
		return 0, 0, err
	}
	if tail, err = p.cfg.Journal.JournalTail(ctx); err != nil {
		return 0, 0, err
	}
	return gen, tail, nil
}

// attest records that the tail-verify passed against this journal. The
// witness is stored WITH the verdict, never separately: an attestation
// that does not say what it attested to is the defect this closes.
func (p *Publisher) attest(gen, tail int64) {
	p.verified = true
	p.verifiedGen = gen
	p.verifiedTail = tail
}

// publishedTailIDs returns the event ids of the last records this peer
// published, newest segment last.
func (p *Publisher) publishedTailIDs() ([]string, error) {
	segs, _, err := segment.ListSegments(p.cfg.SegmentsDir)
	if err != nil {
		return nil, err
	}
	if len(segs) == 0 {
		return nil, nil
	}
	newest := segs[len(segs)-1]
	// The newest segment is the active tail, so a torn frame at its end
	// is an append in flight rather than damage.
	opts := segment.ScanOptions{Key: p.cfg.Key, ExpectPeerID: p.cfg.PeerID}
	res, err := segment.ScanFile(newest.Path, opts)
	if errors.Is(err, segment.ErrIncomplete) && crashedHeader(newest.Path) {
		// A kill during segment creation left a header-only newest
		// segment (MTIX-302). It holds no record and the writer replaces
		// it, so the published tail is the segment before it, if any.
		if len(segs) == 1 {
			return nil, nil
		}
		res, err = segment.ScanFile(segs[len(segs)-2].Path, opts)
	}
	if err != nil {
		return nil, fmt.Errorf("verify relay tail: %w", err)
	}
	records := res.Records
	if len(records) > tailVerifyDepth {
		records = records[len(records)-tailVerifyDepth:]
	}
	ids := make([]string, 0, len(records))
	for _, rec := range records {
		var e struct {
			EventID string `json:"event_id"`
		}
		if err := json.Unmarshal(rec.Payload, &e); err != nil || e.EventID == "" {
			return nil, fmt.Errorf("verify relay tail: record at rs %d carries no event id", rec.RS)
		}
		ids = append(ids, e.EventID)
	}
	return ids, nil
}

// divergedError renders a divergence refusal, naming its recovery. Per
// the FR-21 §9 house rule, an error that does not name the next command
// is a bug — and this one arrives through an innocent operation, so the
// operator has no other clue what to do next.
func (p *Publisher) divergedError(detail string) error {
	return fmt.Errorf("%w: %s; run `mtix sync relay reset-peer` to declare a new publisher epoch",
		ErrPublisherDiverged, detail)
}

// crashedHeader reports whether path is a segment creation killed before its
// header was whole; a read fault answers false so the scan verdict stands.
func crashedHeader(path string) bool {
	ok, err := segment.IsCrashedHeader(path)
	return err == nil && ok
}
