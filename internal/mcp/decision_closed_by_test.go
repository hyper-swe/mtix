// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// MTIX-219.23: the show and list tools name who closed a card, as declared.
func TestDecisionToolsClosedBy(t *testing.T) {
	r := newDecisionRig(t)
	id := r.ok("asker", "mtix_decision_raise", raiseArgs("k1", "any"))["decision_id"].(string)
	read := func() any {
		card := r.ok("worker", "mtix_decision_show", `{"id":"`+id+`"}`)
		require.Contains(t, card, "closed_by")
		listed := r.ok("worker", "mtix_decision_list", `{}`)["decisions"].([]any)[0].(map[string]any)
		require.Equal(t, card["closed_by"], listed["closed_by"])
		return card["closed_by"]
	}
	require.Nil(t, read())

	answer := r.ok("worker", "mtix_decision_answer", `{"id":"`+id+`","option":"yes","request_key":"a"}`)["event_id"].(string)
	require.Nil(t, read(), "an answer does not close a card")
	outcome := r.ok("asker", "mtix_decision_outcome", `{"id":"`+id+`","request_key":"o","answer":"`+answer+`","result":"applied"}`)["event_id"]
	require.Equal(t, map[string]any{"how": "applied", "status": "known", "author": "asker", "event_ids": []any{outcome}}, read())

	require.NoError(t, r.st.DeleteNode(t.Context(), "MTIX-1", false, "admin"))
	got := read().(map[string]any)
	require.Equal(t, "ticket_deleted", got["how"])
	require.Equal(t, "admin", got["author"])
	require.Len(t, got["event_ids"], 1)
}
