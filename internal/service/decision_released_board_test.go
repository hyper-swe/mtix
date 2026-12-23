// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// releasedBoardService opens a decision service on a board whose decision
// tables were never installed (a 0.5.x-born board before this build's first write).
func releasedBoardService(t *testing.T, cfg DecisionConfig) *DecisionService {
	t.Helper()
	svc, _ := releasedBoard(t, cfg, nil)
	return svc
}

// releasedBoard is releasedBoardService whose journal first gets what seed
// writes, the way decisions synced into a 0.5.x board sit in its journal with
// no index. It returns the board's path.
func releasedBoard(t *testing.T, cfg DecisionConfig, seed func(*DecisionService)) (*DecisionService, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "released.db")
	st, err := sqlite.New(path, slog.Default())
	require.NoError(t, err)
	now := time.Now().UTC()
	require.NoError(t, st.CreateNode(context.Background(), &model.Node{ID: "MTIX-1", Project: "MTIX", Title: "t", Status: model.StatusOpen,
		NodeType: model.NodeTypeEpic, Priority: model.PriorityMedium, Weight: 1, CreatedAt: now, UpdatedAt: now, ContentHash: "h"}))
	if seed != nil {
		seeder, err := NewDecisionService(NewSQLiteDecisionStore(st), DecisionConfig{Now: func() time.Time { return time.Now().UTC() }})
		require.NoError(t, err)
		seed(seeder)
	}
	require.NoError(t, st.Close())
	raw, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	for _, trigger := range []string{"decision_delete_removed", "decision_delete_changed", "decision_comment_changed"} {
		_, err := raw.Exec("DROP TRIGGER " + trigger)
		require.NoError(t, err)
	}
	for _, table := range []string{"decision_index_meta", "decision_events", "decision_index", "decision_first_seen",
		"decision_local_meta", "decision_local_writes", "decision_local_proofs", "decision_acks", "decision_ticket_refs"} {
		_, err := raw.Exec("DROP TABLE " + table)
		require.NoError(t, err)
	}
	require.NoError(t, raw.Close())
	st, err = sqlite.New(path, slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	svc, err := NewDecisionService(NewSQLiteDecisionStore(st), cfg)
	require.NoError(t, err)
	return svc, path
}

// MTIX-219.43: list on a never-installed board is an empty page, not an error.
func TestDecisionList_NeverInstalledBoard_IsEmptyPage(t *testing.T) {
	svc := releasedBoardService(t, DecisionConfig{})
	page, err := svc.List(context.Background(), "founder", DecisionFilter{})
	require.NoError(t, err)
	require.Empty(t, page.Views)
	require.Empty(t, page.Next)
}

// MTIX-219.43: the first keyed raise on a never-installed board, under a rate
// limit, succeeds; its key and count lookups read the absent tables as empty.
func TestDecisionRaise_NeverInstalledBoard_FirstKeyedRaiseSucceeds(t *testing.T) {
	svc := releasedBoardService(t, DecisionConfig{RaisePerHour: func() int { return 5 }})
	ctx := context.Background()
	req := baseRequest()
	req.Key = "k1"
	res, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "rk1", Request: req})
	require.NoError(t, err)
	require.Equal(t, DecisionOpen, res.State)
	page, err := svc.List(ctx, "founder", DecisionFilter{})
	require.NoError(t, err)
	require.Len(t, page.Views, 1)
	require.Equal(t, res.EventID, page.Views[0].ID)
}

// syncedRaise is the request already in the journal of a never-installed board.
func syncedRaise(t *testing.T, id *string) func(*DecisionService) {
	return func(seeder *DecisionService) {
		req := baseRequest()
		req.Key = "k1"
		res, err := seeder.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "rk1", Request: req})
		require.NoError(t, err)
		*id = res.EventID
	}
}

func journalRequests(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM sync_events WHERE op_type='comment' AND json_extract(payload,'$.decision.kind')='request'`).Scan(&n))
	return n
}

// MTIX-219.43 review F1: on a never-installed board whose journal already
// holds a synced request, the first raise sees it. A retry is a replay (same
// id, no new request event), not a duplicate.
func TestDecisionRaise_NeverInstalledBoardWithSyncedRequest_RetryReplays(t *testing.T) {
	var first string
	svc, path := releasedBoard(t, DecisionConfig{}, syncedRaise(t, &first))
	require.Equal(t, 1, journalRequests(t, path))
	req := baseRequest()
	req.Key = "k1"
	res, err := svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "rk1", Request: req})
	require.NoError(t, err)
	require.Equal(t, first, res.EventID, "the retry replays the synced request")
	require.True(t, res.Idempotent)
	require.Equal(t, 1, journalRequests(t, path), "no second request event")
}

// MTIX-219.43 review F1: a new raise with the synced request's key supersedes it.
func TestDecisionRaise_NeverInstalledBoardWithSyncedRequest_SameKeySupersedes(t *testing.T) {
	var first string
	svc, _ := releasedBoard(t, DecisionConfig{}, syncedRaise(t, &first))
	ctx := context.Background()
	req := baseRequest()
	req.Key = "k1"
	req.Question = "asked again"
	res, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "rk2", Request: req})
	require.NoError(t, err)
	require.NotEqual(t, first, res.EventID)
	old, err := svc.Show(ctx, first, "founder")
	require.NoError(t, err)
	require.Equal(t, DecisionSuperseded, old.Card.State, "the re-ask supersedes the synced request")
}

// MTIX-219.43 review F1: the synced raise counts toward decisions.raise_per_hour.
func TestDecisionRaise_NeverInstalledBoardWithSyncedRequest_CountsTowardRateLimit(t *testing.T) {
	var first string
	svc, path := releasedBoard(t, DecisionConfig{RaisePerHour: func() int { return 1 }}, syncedRaise(t, &first))
	_, err := svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "rk2", Request: baseRequest()})
	wantCode(t, err, DecisionRateLimited)
	require.Equal(t, 1, journalRequests(t, path))
}
