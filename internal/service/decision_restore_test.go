// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

func TestDecisionRestore_CheckedInbox_FlagsOnlyPostBaselineClosure(t *testing.T) {
	ctx := t.Context()
	source := newDecisionReplica(t, "source")
	source.node(t, "MTIX-1")
	id := source.raise(t, "MTIX-1", "request")
	_, err := source.svc.Withdraw(ctx, WithdrawRequest{Ref: id, Author: "agent-a", RequestKey: "close", Withdraw: model.DecisionWithdraw{ReasonCode: "no_longer_needed"}})
	require.NoError(t, err)
	for _, delay := range []time.Duration{0, time.Hour} {
		t.Run(delay.String(), func(t *testing.T) {
			data, err := source.st.ExportWithInbox(ctx, "MTIX", "")
			require.NoError(t, err)
			require.NoError(t, sqlite.ValidateExport(data))
			require.NotNil(t, data.InboxJournal)
			require.Len(t, data.InboxJournal.Events, 2)
			dest := newDecisionReplica(t, "dest")
			at := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
			dest.st.SetClock(func() time.Time { return at })
			require.NoError(t, dest.st.CompleteDecisionCatchUp(ctx, false))
			at = at.Add(delay)
			_, err = dest.st.Import(ctx, data, sqlite.ImportModeMerge, true)
			require.NoError(t, err)
			view, err := dest.svc.Show(ctx, id, "founder")
			require.NoError(t, err)
			require.Equal(t, DecisionWithdrawn, view.Card.State)
			require.NotNil(t, view.Flags)
			require.Equal(t, delay > 0, view.Flags.ClosedWithoutYourAnswer)
			require.False(t, flagsFor(t, dest.svc, id, "other").ClosedWithoutYourAnswer)
		})
	}
}
