// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestFinishImportTx_RestoredClosure_IndexedBeforeCommit(t *testing.T) {
	for _, delay := range []time.Duration{0, time.Hour} {
		t.Run(delay.String(), func(t *testing.T) {
			s, _ := emitTestStore(t)
			ctx := t.Context()
			now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
			s.SetClock(func() time.Time { return now })
			require.NoError(t, s.CompleteDecisionCatchUp(ctx, false))
			now = now.Add(delay)
			const request = "019b76da-a800-7000-8000-000000000001"
			const closed = "019b76da-a800-7000-8000-000000000002"
			j := &InboxJournal{Version: 1, Events: []inboxJournalEvent{
				{EventID: request, Project: "MTIX", NodeID: "MTIX-1.1", Author: "asker", CreatedAt: "2026-01-01T00:00:00Z", Payload: `{"to":"human","body":"Proceed?","decision":{"v":1,"kind":"request","request_key":"ask","question":"Proceed?","asker":{"kind":"agent"},"answerable_by":"user","requires_outcome":true,"ticket":{"uid":"u","ancestors":["p"],"paths":["MTIX-1.1","MTIX-1"],"path_match":[true,true],"truncated":false}}}`},
				{EventID: closed, Project: "MTIX", NodeID: "MTIX-1.1", Author: "asker", CreatedAt: "2026-01-01T01:00:00Z", Payload: `{"to":"human","body":"Withdrawn","decision":{"v":1,"kind":"withdraw","target":"` + request + `","request_key":"withdraw","reason_code":"no_longer_needed"}}`},
			}}
			arrival := decisionTime(now)
			require.NoError(t, s.WithTx(ctx, func(tx *sql.Tx) error {
				if err := s.finishImportTx(ctx, tx, j); err != nil {
					return err
				}
				var seen string
				if err := tx.QueryRowContext(ctx, `SELECT seen_at FROM decision_first_seen JOIN decision_events USING(event_id)
WHERE event_id=? AND decision_id=? AND kind='withdraw'`, closed, request).Scan(&seen); err != nil {
					return err
				}
				require.Equal(t, arrival, seen)
				return nil
			}))
			now = now.Add(24 * time.Hour)
			after, err := s.DecisionSeenAfterBaseline(ctx, closed)
			require.NoError(t, err)
			require.Equal(t, delay > 0, after)
		})
	}
}
