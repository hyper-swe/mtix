// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestDecisionReindex_RebuildsIndexAndKeepsCards pins that the service owns the
// rebuild (handlers never touch the store, MTIX-219.9): a card raised before
// the rebuild is still shown after it.
func TestDecisionReindex_RebuildsIndexAndKeepsCards(t *testing.T) {
	svc, _ := realDecisionService(t, DecisionConfig{})
	raised := raiseReal(t, svc, "reindex-k1", "Survives?")

	require.NoError(t, svc.Reindex(context.Background()))

	view, err := svc.Show(context.Background(), raised.EventID, "")
	require.NoError(t, err)
	require.Equal(t, raised.EventID, view.ID)
}

// TestDecisionReindex_StoreWithoutIndex_ReturnsInvalidInput pins the refusal
// for a store that keeps no rebuildable index.
func TestDecisionReindex_StoreWithoutIndex_ReturnsInvalidInput(t *testing.T) {
	svc, _ := newTestDecisionService(t)
	err := svc.Reindex(context.Background())
	require.Equal(t, DecisionInvalidInput, DecisionErrorCode(err))
}
