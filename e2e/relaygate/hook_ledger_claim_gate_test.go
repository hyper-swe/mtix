// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package relaygate_test

import (
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// claimLease is long against the relay rig's fixed clock, so no claim is stale.
const claimLease = time.Hour

// relayedCommentEvent builds the three-agent rig, relays one addressed comment
// from A to B and returns B's journal row for it (the event a dispatcher on B
// would claim). B's hooks file is written but nothing has dispatched yet.
func relayedCommentEvent(t *testing.T) (gateRelay, string, sqlite.JournalEvent) {
	t.Helper()
	g := newGateRelay(t, publisherID, "fedcba9876543210")
	mtixDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(mtixDir, "hooks.yaml"), []byte(chainHooks), 0o600))
	g.createNodes(t, 0, 1, 1)
	g.pass(t, 0)
	g.pass(t, 1)
	postComment(t, g, 0, "TEST-1", "planner", "developer", "build it", 1)
	g.pass(t, 0)
	g.pass(t, 1)
	events, err := g.sql(1).ReadJournalSince(t.Context(), 0, 500)
	require.NoError(t, err)
	for _, je := range events {
		if service.NormalizeEvent(je).Name == "comment.addressed" {
			return g, mtixDir, je
		}
	}
	require.FailNow(t, "the relayed comment never reached B's journal")
	return g, mtixDir, sqlite.JournalEvent{}
}

// TestRelayGate_DispatchLedgerClaim_SecondClaimOfRelayedEventLoses pins the
// FR-20 ledger claim on the relay-fed store (MTIX-64.9.1 story 1): the same
// (hook, event seq) is won once, stays lost while the claim is fresh, after it
// is settled, and the ledger holds one claimed row before any prune.
func TestRelayGate_DispatchLedgerClaim_SecondClaimOfRelayedEventLoses(t *testing.T) {
	g, _, je := relayedCommentEvent(t)
	st := g.sql(1)
	ctx := t.Context()

	won, matched, err := st.ClaimHookDispatchEvent(ctx, "wake-developer", je, claimLease)
	require.NoError(t, err)
	require.True(t, matched)
	require.True(t, won, "the first claim of a relayed event wins")

	open, err := st.StaleHookClaims(ctx, 0)
	require.NoError(t, err)
	require.Equal(t, []sqlite.HookClaim{{Hook: "wake-developer", Seq: je.Seq, EventID: je.EventID}}, open,
		"one claimed ledger row for the pair, before any prune")

	steps := []struct {
		name    string
		settle  string
		wantWon bool
	}{
		{name: "fresh claim held by the first owner", wantWon: false},
		{name: "repeat while still held", wantWon: false},
		{name: "terminal outcome recorded", settle: sqlite.OutcomeDelivered, wantWon: false},
		{name: "claim after the terminal outcome", wantWon: false},
	}
	for _, s := range steps {
		if s.settle != "" {
			ok, recErr := st.RecordHookDispatchEventOutcome(ctx, "wake-developer", je, s.settle)
			require.NoError(t, recErr)
			require.True(t, ok)
		}
		got, _, claimErr := st.ClaimHookDispatchEvent(ctx, "wake-developer", je, claimLease)
		require.NoError(t, claimErr, s.name)
		require.Equal(t, s.wantWon, got, s.name)
	}

	other, _, err := st.ClaimHookDispatchEvent(ctx, "wake-tester", je, claimLease)
	require.NoError(t, err)
	require.True(t, other, "the ledger key is the pair: another hook claims the same event")
}

// TestRelayGate_DispatchLedgerClaim_RacingClaimersOnRelayedEventHaveOneWinner
// races concurrent claimers on one (hook, seq) and requires exactly one win.
func TestRelayGate_DispatchLedgerClaim_RacingClaimersOnRelayedEventHaveOneWinner(t *testing.T) {
	g, _, je := relayedCommentEvent(t)
	const claimers = 8
	wins := make(chan bool, claimers)
	var wg sync.WaitGroup
	for range claimers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			won, _, err := g.sql(1).ClaimHookDispatchEvent(t.Context(), "wake-developer", je, claimLease)
			if err != nil {
				wins <- false
				t.Errorf("claim: %v", err)
				return
			}
			wins <- won
		}()
	}
	wg.Wait()
	close(wins)
	won := 0
	for w := range wins {
		if w {
			won++
		}
	}
	require.Equal(t, 1, won, "exactly one claimer wins the ledger pair")
}

// TestRelayGate_DispatchLedgerClaim_ConcurrentDispatchersFireRelayedWakeOnce
// runs two dispatchers on B at once over the relayed comment: one hook_log
// row and one inbox row, however the passes interleave.
func TestRelayGate_DispatchLedgerClaim_ConcurrentDispatchersFireRelayedWakeOnce(t *testing.T) {
	g, mtixDir, _ := relayedCommentEvent(t)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			service.NewHooksDispatcher(g.sql(1), mtixDir, slog.New(slog.DiscardHandler)).Dispatch(t.Context())
		}()
	}
	wg.Wait()
	require.Equal(t, []string{"delivered"}, ledgerOutcomes(t, g.sql(1), "wake-developer"))
	inbox, err := g.sql(1).InboxList(t.Context(), "developer")
	require.NoError(t, err)
	require.Len(t, inbox, 1)
}
