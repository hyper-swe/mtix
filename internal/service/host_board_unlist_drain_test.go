// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0
package service_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/oplocal"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// A pass that loses the race with an operator unlist (FR-20.4, MTIX-112.19.13)
// stops at the drain: no heartbeat, no guard or scan, and no lane learned.
func TestHostBoard_PassLosesDrainRaceToUnlist_StopsBeforeHeartbeatAndLaneLearning(t *testing.T) {
	f := newHostFixture(t)
	payload, err := json.Marshal(map[string]string{"agent_id": "worker", "harness": "codex", "lane_path": f.root})
	require.NoError(t, err)
	for _, kind := range []string{"lane", "list"} {
		_, err = f.store.EnqueueAttachPending(t.Context(), sqlite.AttachPending{Kind: kind, BoardKey: f.key, Path: f.root, Payload: string(payload), QueuedAt: f.now.Format(time.RFC3339Nano)})
		require.NoError(t, err)
	}
	d, err := service.NewHostDispatcher(service.HostDispatcherOptions{State: f.state, OpenBoard: func(ctx context.Context, _ oplocal.ListedBoard) (*service.HostBoard, error) {
		// The operator unlists after the dispatcher read the registry and before the drain.
		require.NoError(t, f.state.UnlistCheckout(ctx, f.root, f.now))
		return f.board(), nil
	}})
	require.NoError(t, err)

	passErr := d.Pass(t.Context())

	require.ErrorIs(t, passErr, model.ErrNotFound)
	beats, err := f.store.ListDispatcherHeartbeats(t.Context(), f.host, "test-uid")
	require.NoError(t, err)
	require.Empty(t, beats, "an unlisted checkout must not record a heartbeat")
	ids, err := f.state.LaneIDs(t.Context(), oplocal.LaneLocation{Harness: "codex", BoardKey: f.key, Root: f.root, Path: f.root})
	require.NoError(t, err)
	require.Empty(t, ids, "an unlisted checkout must not learn lane rows")
	listed, err := f.state.ListedBoards(t.Context())
	require.NoError(t, err)
	require.Empty(t, listed, "the pass must not list the checkout again")
}
