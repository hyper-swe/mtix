// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestDecisionShowNamesTheTicket pins that a card names its ticket (MTIX-219.9
// needs the TICKET column): the request's node id is read from the journal.
func TestDecisionShowNamesTheTicket(t *testing.T) {
	svc, _ := realDecisionService(t, DecisionConfig{})
	raised := raiseReal(t, svc, "node-k1", "Which ticket?")
	view, err := svc.Show(context.Background(), raised.EventID, "")
	require.NoError(t, err)
	require.Equal(t, "MTIX-1", view.NodeID)

	page, err := svc.List(context.Background(), "", DecisionFilter{})
	require.NoError(t, err)
	require.Len(t, page.Views, 1)
	require.Equal(t, "MTIX-1", page.Views[0].NodeID)
}
