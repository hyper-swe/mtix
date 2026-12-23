// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestDecisionRaise_LateRetryAtAnyDepth_ReturnsFirstResult pins ADR-008 section
// 4.5 beyond depth 2: after N same-key re-asks, a retry of any earlier ask under
// its own request_key returns that ask's first result and writes nothing. The
// stored middle asks carry supersedes of their own, which a rebuilt retry does
// not, so the comparison must leave supersedes out (mtix-5 probe, 219.8 r2 S1).
func TestDecisionRaise_LateRetryAtAnyDepth_ReturnsFirstResult(t *testing.T) {
	for _, depth := range []int{2, 3, 4, 6} {
		t.Run(fmt.Sprintf("depth_%d", depth), func(t *testing.T) {
			svc, _ := realDecisionService(t, DecisionConfig{})
			ctx := context.Background()
			ask := func(i int) (DecisionResult, error) {
				req := baseRequest()
				req.Key = "hs1:gate"
				req.Question = fmt.Sprintf("Merge it, ask %d?", i)
				return svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: fmt.Sprintf("k%d", i), Request: req})
			}
			first := make([]DecisionResult, depth+1)
			for i := 1; i <= depth; i++ {
				res, err := ask(i)
				require.NoError(t, err, "ask %d", i)
				first[i] = res
			}
			for i := 1; i <= depth; i++ {
				retry, err := ask(i)
				require.NoError(t, err, "late retry of ask %d of %d", i, depth)
				require.Equal(t, first[i].EventID, retry.EventID, "retry of ask %d", i)
				require.True(t, retry.Idempotent, "retry of ask %d", i)
			}
			v, err := svc.Show(ctx, first[depth].EventID, "founder")
			require.NoError(t, err)
			require.Equal(t, DecisionOpen, v.Card.State, "the retries wrote nothing: the last ask is still live")
		})
	}
}
