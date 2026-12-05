// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// appendOrdinary appends the batch's rows in journal order and advances the
// cursor to the batch's last row, held rows included, even when nothing is
// appended (audit r3 N3: a batch that ends in held rows must not block the
// rows behind it). A segment that holds a release run is never appended to
// (FR-21 §6.2): the rows go into a fresh one.
func (p *Publisher) appendOrdinary(ctx context.Context, pass *passWriter, b orderBatch) (int, error) {
	if len(b.rows) == 0 {
		if b.last <= pass.cursor {
			return 0, nil
		}
		pass.cursor = b.last
		return 0, p.cfg.Journal.AdvanceRelayPushCursor(ctx, b.last, pass.w.NextRS())
	}
	if pass.content == segRelease {
		if err := pass.w.Rotate(); err != nil {
			return 0, err
		}
	}
	pass.content = segOther
	n, err := p.appendRows(ctx, b.rows, b.last, pass.w)
	if err == nil {
		pass.cursor = b.last
	}
	return n, err
}

// appendRows frames each row and advances the cursor to through behind the
// batch.
func (p *Publisher) appendRows(ctx context.Context, rows []sqlite.RelayJournalEvent, through int64, w *segment.Writer) (int, error) {
	appended := 0
	for _, row := range rows {
		payload, marshalErr := json.Marshal(row.Event)
		if marshalErr != nil {
			return appended, fmt.Errorf("encode event %s: %w", format.EventID(row.Event.EventID), marshalErr)
		}
		if _, appendErr := w.Append(payload); appendErr != nil {
			// Everything appended before this point is real and on the
			// medium; bank it so the retry starts from here rather than
			// republishing what already landed.
			return appended, p.bank(ctx, rows, appended, w, appendErr)
		}
		appended++
	}
	if err := p.cfg.Journal.AdvanceRelayPushCursor(ctx, through, w.NextRS()); err != nil {
		return appended, err
	}
	return appended, nil
}

// bank advances the cursor over the records that did land before an
// append failed, then returns the failure.
//
// Advancing here is safe for the same reason the ordinary path is: the
// bytes are already on the medium. Skipping this would republish them
// next tick, which is merely wasteful — but leaving the cursor behind a
// growing prefix makes every retry longer than the last.
func (p *Publisher) bank(ctx context.Context, rows []sqlite.RelayJournalEvent, appended int, w *segment.Writer, cause error) error {
	if appended == 0 {
		return cause
	}
	if err := p.cfg.Journal.AdvanceRelayPushCursor(ctx, rows[appended-1].Seq, w.NextRS()); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}
