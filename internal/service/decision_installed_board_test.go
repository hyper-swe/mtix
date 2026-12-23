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

// installedBoardWithUnscannedRequest opens a decision service on a board whose
// decision index is installed and scanned (one write done, so the watermark is
// set), whose journal then gets a request from a peer copy of the board with
// no scan: the request sits past the watermark, outside the index, the way a
// request lands that a write path appended without indexing it (MTIX-219.45).
// It returns the board's path and the request's event ID.
func installedBoardWithUnscannedRequest(t *testing.T, cfg DecisionConfig) (*DecisionService, string, string) {
	t.Helper()
	return installedBoard(t, cfg, true)
}

// installedBoard appends a peer's request past the scan watermark of an
// installed board, after the board's store is opened (openFirst) or before it.
func installedBoard(t *testing.T, cfg DecisionConfig, openFirst bool) (*DecisionService, string, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	path, peerPath := filepath.Join(dir, "board.db"), filepath.Join(dir, "peer.db")
	st, err := sqlite.New(path, slog.Default())
	require.NoError(t, err)
	now := time.Now().UTC()
	require.NoError(t, st.CreateNode(ctx, &model.Node{ID: "MTIX-1", Project: "MTIX", Title: "t", Status: model.StatusOpen,
		NodeType: model.NodeTypeEpic, Priority: model.PriorityMedium, Weight: 1, CreatedAt: now, UpdatedAt: now, ContentHash: "h"}))
	require.NoError(t, st.Close())
	raw, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	var watermark int64
	require.NoError(t, raw.QueryRow("SELECT watermark_rowid FROM decision_index_meta WHERE id=1").Scan(&watermark))
	require.NotZero(t, watermark, "the board's first write installed and scanned the index")
	_, err = raw.Exec("VACUUM INTO ?", peerPath)
	require.NoError(t, err)
	require.NoError(t, raw.Close())

	// The peer raises the request on its own copy of the board.
	peer, err := sqlite.New(peerPath, slog.Default())
	require.NoError(t, err)
	seeder, err := NewDecisionService(NewSQLiteDecisionStore(peer), DecisionConfig{Now: func() time.Time { return time.Now().UTC() }})
	require.NoError(t, err)
	req := baseRequest()
	req.Key = "k1"
	res, err := seeder.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "rk1", Request: req})
	require.NoError(t, err)
	require.NoError(t, peer.Close())

	if openFirst {
		st, err = sqlite.New(path, slog.Default())
		require.NoError(t, err)
	}

	// Append it to the board's journal past the watermark, without a scan.
	raw, err = sql.Open("sqlite", path)
	require.NoError(t, err)
	conn, err := raw.Conn(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_, err = conn.ExecContext(ctx, "ATTACH DATABASE ? AS peer", peerPath)
	require.NoError(t, err)
	_, err = conn.ExecContext(ctx, "INSERT INTO main.sync_events SELECT * FROM peer.sync_events WHERE event_id=?", res.EventID)
	require.NoError(t, err)
	_, err = conn.ExecContext(ctx, "UPDATE main.sync_events SET sync_status='applied' WHERE event_id=?", res.EventID)
	require.NoError(t, err)
	var past, indexed bool
	require.NoError(t, conn.QueryRowContext(ctx, `SELECT (SELECT rowid FROM sync_events WHERE event_id=?)>(SELECT watermark_rowid FROM decision_index_meta WHERE id=1),
 EXISTS(SELECT 1 FROM decision_events WHERE event_id=?)`, res.EventID, res.EventID).Scan(&past, &indexed))
	require.True(t, past, "the request is past the watermark")
	require.False(t, indexed, "the request is not in the index")
	_, err = conn.ExecContext(ctx, "DETACH DATABASE peer")
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	require.NoError(t, raw.Close())

	if !openFirst {
		st, err = sqlite.New(path, slog.Default())
		require.NoError(t, err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	svc, err := NewDecisionService(NewSQLiteDecisionStore(st), cfg)
	require.NoError(t, err)
	return svc, path, res.EventID
}

func decisionWatermark(t *testing.T, path string) int64 {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	var w int64
	require.NoError(t, db.QueryRow("SELECT watermark_rowid FROM decision_index_meta WHERE id=1").Scan(&w))
	return w
}

// MTIX-219.45: on an installed board, a retry of a request that sits past the
// scan watermark replays it (same id, no new request event), not a duplicate.
func TestDecisionRaise_InstalledBoardWithUnscannedRequest_RetryReplays(t *testing.T) {
	svc, path, first := installedBoardWithUnscannedRequest(t, DecisionConfig{})
	require.Equal(t, 1, journalRequests(t, path))
	req := baseRequest()
	req.Key = "k1"
	res, err := svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "rk1", Request: req})
	require.NoError(t, err)
	require.Equal(t, first, res.EventID, "the retry replays the unscanned request")
	require.True(t, res.Idempotent)
	require.Equal(t, 1, journalRequests(t, path), "no second request event")
}

// MTIX-219.45: a new raise with the unscanned request's key supersedes it.
func TestDecisionRaise_InstalledBoardWithUnscannedRequest_SameKeySupersedes(t *testing.T) {
	svc, _, first := installedBoardWithUnscannedRequest(t, DecisionConfig{})
	ctx := context.Background()
	req := baseRequest()
	req.Key = "k1"
	req.Question = "asked again"
	res, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "rk2", Request: req})
	require.NoError(t, err)
	require.NotEqual(t, first, res.EventID)
	old, err := svc.Show(ctx, first, "founder")
	require.NoError(t, err)
	require.Equal(t, DecisionSuperseded, old.Card.State, "the re-ask supersedes the unscanned request")
}

// MTIX-219.45: the unscanned request counts toward decisions.raise_per_hour.
func TestDecisionRaise_InstalledBoardWithUnscannedRequest_CountsTowardRateLimit(t *testing.T) {
	svc, path, _ := installedBoardWithUnscannedRequest(t, DecisionConfig{RaisePerHour: func() int { return 1 }})
	_, err := svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "rk2", Request: baseRequest()})
	wantCode(t, err, DecisionRateLimited)
	require.Equal(t, 1, journalRequests(t, path))
}

// MTIX-219.45: reads alone never scan. A row that lands after the open stays
// past the watermark through List and Show.
func TestDecisionReads_InstalledBoardWithUnscannedRequest_DoNotScan(t *testing.T) {
	svc, path, first := installedBoardWithUnscannedRequest(t, DecisionConfig{})
	before := decisionWatermark(t, path)
	ctx := context.Background()
	_, err := svc.List(ctx, "founder", DecisionFilter{})
	require.NoError(t, err)
	require.Equal(t, before, decisionWatermark(t, path), "list advanced the watermark")
	_, err = svc.Show(ctx, first, "founder")
	require.Error(t, err, "show does not index the request")
	require.Equal(t, before, decisionWatermark(t, path), "show advanced the watermark")
}

// ADR-008 3.3, gap indexing: rows written while the board was closed are
// indexed by the writable open, so the first read sees them.
func TestDecisionReads_OpenWithGap_IndexesBeforeTheFirstRead(t *testing.T) {
	svc, _, first := installedBoard(t, DecisionConfig{}, false)
	view, err := svc.Show(context.Background(), first, "founder")
	require.NoError(t, err)
	require.Equal(t, DecisionOpen, view.Card.State)
}

// When the repair on open fails, the open succeeds and reads refuse: never an
// empty list without a word.
func TestDecisionReads_OpenWithGapRepairFails_Refuse(t *testing.T) {
	_, path, first := installedBoardWithUnscannedRequest(t, DecisionConfig{})
	raw, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	_, err = raw.Exec(`CREATE TRIGGER block_repair BEFORE UPDATE ON decision_index_meta
		BEGIN SELECT RAISE(ABORT, 'repair blocked'); END`)
	require.NoError(t, err)
	require.NoError(t, raw.Close())
	before := decisionWatermark(t, path)

	st, err := sqlite.New(path, slog.Default())
	require.NoError(t, err, "a failed repair does not fail the open")
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	svc, err := NewDecisionService(NewSQLiteDecisionStore(st), DecisionConfig{Now: func() time.Time { return time.Now().UTC() }})
	require.NoError(t, err)
	const stale = "decision index is stale; run mtix decisions reindex"
	_, err = svc.List(context.Background(), "founder", DecisionFilter{})
	require.ErrorContains(t, err, stale)
	_, err = svc.Show(context.Background(), first, "founder")
	require.ErrorContains(t, err, stale)
	require.Equal(t, before, decisionWatermark(t, path), "the failed repair changed nothing")
}

// MTIX-219.45 step 5: answer, withdraw and the acks resolve and load the card
// through the index before their write, the same gap as Raise. On an installed
// board each sees a request that sits past the scan watermark.
func TestDecisionWrites_InstalledBoardWithUnscannedRequest_SeeTheRequest(t *testing.T) {
	ctx := context.Background()
	t.Run("answer", func(t *testing.T) {
		svc, _, first := installedBoardWithUnscannedRequest(t, DecisionConfig{})
		res, err := ans(svc, first, "founder", "a1", okAnswer("approve"))
		require.NoError(t, err)
		require.Equal(t, DecisionAnswered, res.State)
	})
	t.Run("withdraw", func(t *testing.T) {
		svc, _, first := installedBoardWithUnscannedRequest(t, DecisionConfig{})
		res, err := svc.Withdraw(ctx, WithdrawRequest{Ref: first, Author: "agent-a", RequestKey: "w1", Withdraw: model.DecisionWithdraw{ReasonCode: "moot"}})
		require.NoError(t, err)
		require.Equal(t, DecisionWithdrawn, res.State)
	})
	t.Run("set aside", func(t *testing.T) {
		svc, _, first := installedBoardWithUnscannedRequest(t, DecisionConfig{})
		require.NoError(t, svc.SetAside(ctx, first, "founder"))
		view, err := svc.Show(ctx, first, "founder")
		require.NoError(t, err)
		require.True(t, view.Flags.SetAside)
	})
}

// MTIX-219.45 review F2: sync discard-local wipes the journal on the board's
// own writer and leaves the decision index alone, so the index still holds a
// request the journal no longer has, while no row sits past the watermark
// (rowids restart at 1). A raise retry with that request's key must not
// replay the discarded request: the catch-up sees the stale identity
// (watermark row gone, indexed event gone) and rebuilds before the lookups.
func TestDecisionRaise_AfterDiscardLocal_RetryDoesNotReplayDiscardedRequest(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "board.db")
	st, err := sqlite.New(path, slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	createTicket := func() {
		now := time.Now().UTC()
		require.NoError(t, st.CreateNode(ctx, &model.Node{ID: "MTIX-1", Project: "MTIX", Title: "t", Status: model.StatusOpen,
			NodeType: model.NodeTypeEpic, Priority: model.PriorityMedium, Weight: 1, CreatedAt: now, UpdatedAt: now, ContentHash: "h"}))
	}
	createTicket()
	svc, err := NewDecisionService(NewSQLiteDecisionStore(st), DecisionConfig{Now: func() time.Time { return time.Now().UTC() }})
	require.NoError(t, err)
	raise := func() DecisionResult {
		req := baseRequest()
		req.Key = "k1"
		res, rerr := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "rk1", Request: req})
		require.NoError(t, rerr)
		return res
	}
	ghost := raise()

	require.NoError(t, sqlite.DiscardLocal(ctx, st, t.TempDir()))
	require.Equal(t, 0, journalRequests(t, path), "discard-local dropped the request from the journal")
	createTicket()

	res := raise()
	require.NotEqual(t, ghost.EventID, res.EventID, "the retry raised a new request, not a replay of the discarded one")
	require.False(t, res.Idempotent)
	require.Equal(t, 1, journalRequests(t, path))
}
