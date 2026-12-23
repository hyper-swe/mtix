// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// TestDecisionResolveShortIDPrefix pins that a read accepts a unique prefix of
// the short id (ADR-008 section 2.1), not only a full short id.
func TestDecisionResolveShortIDPrefix(t *testing.T) {
	svc, _ := realDecisionService(t, DecisionConfig{})
	raised := raiseReal(t, svc, "pfx-1", "Prefix?")
	short := DecisionShortID(raised.EventID)

	view, err := svc.Show(context.Background(), short[:5], "")
	require.NoError(t, err)
	require.Equal(t, raised.EventID, view.ID, "d- plus two hex characters resolves when unique")

	_, err = svc.Show(context.Background(), "d-", "")
	require.Error(t, err, "a bare d- is not a reference")
}

// TestDecisionAmbiguousPrefixListsCandidates pins section 2.1: an ambiguous
// prefix is an error that lists the candidates.
func TestDecisionAmbiguousPrefixListsCandidates(t *testing.T) {
	for _, count := range []int{2, 6} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			svc, st := realDecisionService(t, DecisionConfig{})
			node, err := st.GetNode(t.Context(), "MTIX-1")
			require.NoError(t, err)
			// Fixed UUIDv7 requests with distinct d-a... labels. Insert
			// backwards to distinguish query order from journal order.
			ids := make([]string, count)
			for i := count - 1; i >= 0; i-- {
				id := fmt.Sprintf("01941f29-7c00-7000-8000-%012d", []int{4, 29, 36, 47, 52, 59}[i])
				ids[i] = id
				require.True(t, strings.HasPrefix(DecisionShortID(id), "d-a"))
				body, err := json.Marshal(map[string]any{
					"author_id": "agent-a", "to": "worker", "body": "Review?",
					"decision": map[string]any{
						"v": 1, "kind": "request", "request_key": id, "question": "Review?",
						"ticket": model.DecisionTicket{UID: node.UID, Ancestors: []string{}, Paths: []string{node.ID}, PathMatch: []bool{true}},
					},
				})
				require.NoError(t, err)
				seq := int64(10 + count - i)
				event := &model.SyncEvent{
					EventID: id, ProjectPrefix: "MTIX", NodeID: node.ID, UID: node.UID, OpType: model.OpComment,
					Payload: body, WallClockTS: 1735689600000, LamportClock: seq, VectorClock: model.VectorClock{"agent-a": seq},
					AuthorID: "agent-a", AuthorMachineHash: "0123456789abcdef", SyncStatus: model.SyncStatusApplied,
				}
				require.NoError(t, st.WithTx(t.Context(), func(tx *sql.Tx) error {
					return st.IdempotentApply(t.Context(), tx, event)
				}))
				view, err := svc.Show(t.Context(), id, "")
				require.NoError(t, err)
				require.Equal(t, DecisionOpen, view.Card.State)
			}
			_, err = svc.Show(t.Context(), "d-a", "")
			require.Equal(t, DecisionAmbiguousID, DecisionErrorCode(err))
			want := []string{DecisionShortID(ids[0]), DecisionShortID(ids[1])}
			if count == 6 {
				want = ids[:5]
			}
			var detail *DecisionError
			require.ErrorAs(t, err, &detail)
			require.Equal(t, "decision id is ambiguous; candidates: "+strings.Join(want, ", "), detail.Msg)
		})
	}
}
