// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package relaygate_test

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/hyper-swe/mtix/internal/testutil/hostguard"
	"github.com/stretchr/testify/require"
)

// chainHooks is the worker host's placement: one hook per wake in the chain.
// Delivery is by inbox so the ledger, not a spawned process, is the evidence.
const chainHooks = `
hooks:
  - name: wake-developer
    match: { events: [comment.addressed], to-agent: developer }
    deliver: [inbox]
  - name: wake-tester
    match: { events: [status.changed], status-to: [done], to-agent: tester }
    deliver: [inbox]
`

// ledgerOutcomes returns the outcomes of every firing a hook made on a store.
// The FR-20 dispatch ledger prunes terminal claims once the scan floor passes
// them, so the durable evidence of "won the ledger claim and fired" is the
// hook audit log, which is written only by a claim winner.
func ledgerOutcomes(t *testing.T, st *sqlite.Store, hook string) []string {
	t.Helper()
	entries, err := st.ReadHookLog(t.Context(), 1000)
	require.NoError(t, err)
	var out []string
	for _, e := range entries {
		if e.Hook == hook {
			out = append(out, e.Outcome)
		}
	}
	return out
}

// postComment appends one addressed comment to the node's annotation thread
// on peer i, as the CLI's comment --to does.
func postComment(t *testing.T, g gateRelay, i int, nodeID, from, to, text string, n int) {
	t.Helper()
	node, err := g.sql(i).GetNode(t.Context(), nodeID)
	require.NoError(t, err)
	anns := append(node.Annotations, model.Annotation{
		ID: "ann-" + to + "-" + text[:1], Author: from, Text: text, Addressee: to,
		CreatedAt: time.Date(2026, 7, 12, 0, 0, n, 0, time.UTC),
	})
	require.NoError(t, g.sql(i).SetAnnotations(t.Context(), nodeID, anns))
}

// TestRelayGate_ThreeAgentChain_WakesExactlyOnceWithZeroRelays is the FR-21
// §11.1 release chain (MTIX-64.9.1): planner on machine A, developer and
// tester on machine B, joined only by one shared directory. Every hop moves
// by a relay pass; each wake fires exactly once on B's FR-20 dispatch ledger,
// however many restarts and repeated dispatch passes follow.
func TestRelayGate_ThreeAgentChain_WakesExactlyOnceWithZeroRelays(t *testing.T) {
	require.NoError(t, hostguard.Assert(), "the gate runs with no network")
	g := newGateRelay(t, publisherID, "fedcba9876543210")
	mtixDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(mtixDir, "hooks.yaml"), []byte(chainHooks), 0o600))
	newDispatcher := func() *service.HooksDispatcher {
		return service.NewHooksDispatcher(g.sql(1), mtixDir, slog.New(slog.DiscardHandler))
	}
	ctx := t.Context()

	g.createNodes(t, 0, 1, 1)
	g.pass(t, 0)
	g.pass(t, 1)

	// 1. Planner (A) comments --to developer; developer's wake fires once on B.
	postComment(t, g, 0, "TEST-1", "planner", "developer", "build it", 1)
	g.pass(t, 0)
	g.pass(t, 1)
	newDispatcher().Dispatch(ctx)
	require.Equal(t, []string{"delivered"}, ledgerOutcomes(t, g.sql(1), "wake-developer"))
	inbox, err := g.sql(1).InboxList(ctx, "developer")
	require.NoError(t, err)
	require.Len(t, inbox, 1)
	require.Equal(t, "build it", inbox[0].Body)

	// Restarts and repeated dispatch re-fire nothing.
	g.pass(t, 1)
	newDispatcher().Dispatch(ctx)
	newDispatcher().Dispatch(ctx)
	require.Equal(t, []string{"delivered"}, ledgerOutcomes(t, g.sql(1), "wake-developer"))

	// 2. Developer acks, works, sets done: the status hook wakes the tester.
	require.NoError(t, g.sql(1).InboxAck(ctx, "developer", inbox[0].Seq))
	require.NoError(t, g.sql(1).TransitionStatus(ctx, "TEST-1", model.StatusInProgress, "", "developer"))
	require.NoError(t, g.sql(1).TransitionStatus(ctx, "TEST-1", model.StatusDone, "", "developer"))
	newDispatcher().Dispatch(ctx)
	newDispatcher().Dispatch(ctx)
	require.Equal(t, []string{"delivered"}, ledgerOutcomes(t, g.sql(1), "wake-tester"))
	testerInbox, err := g.sql(1).InboxList(ctx, "tester")
	require.NoError(t, err)
	require.Len(t, testerInbox, 1)

	// 3. Tester comments --to planner; it reaches the planner's inbox on A.
	postComment(t, g, 1, "TEST-1", "tester", "planner", "verified", 2)
	g.pass(t, 1)
	g.pass(t, 0)
	plannerInbox, err := g.sql(0).InboxList(ctx, "planner")
	require.NoError(t, err)
	require.Len(t, plannerInbox, 1)
	require.Equal(t, "verified", plannerInbox[0].Body)
	require.Empty(t, ledgerOutcomes(t, g.sql(0), "wake-developer"), "A places no hook, so it never wakes")
	require.Equal(t, []string{"delivered"}, ledgerOutcomes(t, g.sql(1), "wake-developer"))
}
