// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

func TestAnswer_AnotherListedAuthor_RecordsDistinctEvent(t *testing.T) {
	for _, tc := range []struct {
		option string
		state  DecisionState
	}{{"approve", DecisionAnswered}, {"amend", DecisionConflicted}} {
		t.Run(tc.option, func(t *testing.T) {
			svc, st := newTestDecisionService(t)
			id := seed(t, st, func(r *model.DecisionRequest) { r.Answerers = []string{"reader-a", "reader-b"} })
			first := seedAnswer(t, st, "reader-a", id, "approve", "ok")
			res, err := ans(svc, id, "reader-b", "second", okAnswer(tc.option))
			require.NoError(t, err)
			require.False(t, res.Idempotent)
			require.NotEmpty(t, res.EventID)
			require.NotEqual(t, first, res.EventID)
			require.Equal(t, tc.state, res.State)
			require.Len(t, st.writes, 1)
			require.Equal(t, "reader-b", st.writes[0].Author)
		})
	}
}
