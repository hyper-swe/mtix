// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// TestDecisionListKeyFilter_MatchOnLaterPage_IsFound: the key filter runs
// before the page is cut, so a page of one finds each matching card although
// the first unfiltered page holds another, and the cursor belongs to the key.
func TestDecisionListKeyFilter_MatchOnLaterPage_IsFound(t *testing.T) {
	ctx := context.Background()
	svc, st := newTestDecisionService(t)
	keyed := func(key string) string {
		return seed(t, st, func(r *model.DecisionRequest) { r.Key = key })
	}
	keyed("other") // the fake store lists cards in seed order, so this one fills the first page
	want := map[string]bool{keyed("gate-2:abc"): true}
	keyed("other")
	want[keyed("gate-2:abc")] = true
	keyed("")
	keyed("other")

	first, err := svc.List(ctx, "", DecisionFilter{Limit: 1})
	require.NoError(t, err)
	require.Len(t, first.Views, 1)
	require.False(t, want[first.Views[0].ID], "the first unfiltered page holds no match")

	got := map[string]bool{}
	f := DecisionFilter{Key: "gate-2:abc", Limit: 1}
	page, err := svc.List(ctx, "", f)
	require.NoError(t, err)
	require.Len(t, page.Views, 1)
	require.NotEmpty(t, page.Next)
	got[page.Views[0].ID] = true

	_, err = svc.List(ctx, "", DecisionFilter{Key: "other", Limit: 1, Cursor: page.Next})
	require.Equal(t, DecisionInvalidInput, DecisionErrorCode(err), "a cursor is bound to the key it was made for")

	f.Cursor = page.Next
	page, err = svc.List(ctx, "", f)
	require.NoError(t, err)
	require.Len(t, page.Views, 1)
	require.Empty(t, page.Next, "no further match: the last page has no cursor")
	got[page.Views[0].ID] = true
	require.Equal(t, want, got)
}
