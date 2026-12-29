// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"encoding/json"
	"testing"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func seedBackfillDeletedEndpoints(t *testing.T, source *sqlite.Store) {
	t.Helper()
	ctx := t.Context()
	seedBackfillRich(t, source) // TEST-1 has fields, comments, status and links in both directions with TEST-2.
	require.NoError(t, source.CreateNode(ctx, backfillBehaviorNode(4)))
	seedBackfillNode(t, source, "TEST-4.1", "TEST-4", 1, 1, backfillCreated)
	for _, edge := range []struct{ from, to string }{
		{"TEST-1", "TEST-4"},   // both endpoints will be deleted
		{"TEST-2", "TEST-4.1"}, // both endpoints stay live
	} {
		require.NoError(t, source.AddDependency(ctx, &model.Dependency{
			FromID: edge.from, ToID: edge.to, DepType: model.DepTypeRelated,
		}))
	}
	for _, id := range []string{"TEST-1", "TEST-4"} {
		require.NoError(t, source.DeleteNode(ctx, id, false, "legacy-owner"))
	}
	clearBackfillJournal(t, source)
}

func TestBackfill_SoftDeletedEndpoints_OnlyLiveStateReachesPeer(t *testing.T) {
	source, peer := backfillBehaviorStore(t), backfillBehaviorStore(t)
	seedBackfillDeletedEndpoints(t, source)
	ctx := t.Context()
	want := sqlite.BackfillResult{NodeCount: 2, CreateEvents: 2, LinkDepEvents: 1, TotalEvents: 3}
	dry, err := source.BackfillDryRun(ctx)
	require.NoError(t, err)
	assert.Equal(t, want, dry, "dry-run counts")
	result, err := source.Backfill(ctx, false)
	require.NoError(t, err)
	assert.Equal(t, want, result, "emitted counts")

	events := backfillEvents(t, source)
	for _, event := range events {
		assert.Contains(t, []string{"TEST-4.1", "TEST-2"}, event.NodeID)
		switch event.OpType {
		case model.OpCreateNode:
			var p model.CreateNodePayload
			require.NoError(t, json.Unmarshal(event.Payload, &p))
			assert.Empty(t, p.ParentID, "live orphan must not name its deleted parent")
		case model.OpLinkDep:
			var p model.LinkDepPayload
			require.NoError(t, json.Unmarshal(event.Payload, &p))
			assert.Equal(t, "TEST-2", event.NodeID)
			assert.Equal(t, "TEST-4.1", p.DependsOnNodeID)
		default:
			t.Errorf("unexpected %s event for %s", event.OpType, event.NodeID)
		}
	}
	replayBackfill(t, peer, events)
	quarantined, err := peer.CountQuarantined(ctx)
	require.NoError(t, err)
	require.Zero(t, quarantined)
	require.Equal(t, [][]any{{"TEST-2"}, {"TEST-4.1"}}, backfillRawRows(t, peer.WriteDB(), "SELECT id FROM nodes ORDER BY id"))
	require.Equal(t, [][]any{{"TEST-2", "TEST-4.1"}}, backfillRawRows(t, peer.WriteDB(), "SELECT from_id,to_id FROM dependencies"))
}
