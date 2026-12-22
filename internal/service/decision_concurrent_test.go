// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// twoProcessBoard opens one board file through two stores, the way two mtix
// processes share a board, each with its own decision service (MTIX-219.46).
func twoProcessBoard(t *testing.T, cfg DecisionConfig) (first, second *DecisionService, path string) {
	t.Helper()
	ctx := context.Background()
	path = filepath.Join(t.TempDir(), "board.db")
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	open := func() *DecisionService {
		st, err := sqlite.New(path, slog.Default())
		require.NoError(t, err)
		t.Cleanup(func() { _ = st.Close() })
		svc, err := NewDecisionService(NewSQLiteDecisionStore(st), cfg)
		require.NoError(t, err)
		return svc
	}
	st, err := sqlite.New(path, slog.Default())
	require.NoError(t, err)
	now := time.Now().UTC()
	require.NoError(t, st.CreateNode(ctx, &model.Node{ID: "MTIX-1", Project: "MTIX", Title: "t", Status: model.StatusOpen,
		NodeType: model.NodeTypeEpic, Priority: model.PriorityMedium, Weight: 1, CreatedAt: now, UpdatedAt: now, ContentHash: "h"}))
	require.NoError(t, st.Close())
	return open(), open(), path
}

// inOrder runs both operations so that each finishes its lookups before
// either writes, then the first writes and commits before the second writes:
// the race the fence closes, made deterministic. The hook holds only the first
// attempt; a redo runs straight through. If the second fails before its
// write, the first is released at once instead of waiting forever.
func inOrder(t *testing.T, first, second *DecisionService, runFirst, runSecond func()) {
	t.Helper()
	secondLooked, firstDone := make(chan struct{}), make(chan struct{})
	var onceFirst, onceSecond, onceLooked sync.Once
	looked := func() { onceLooked.Do(func() { close(secondLooked) }) }
	first.beforeWrite = func() { onceFirst.Do(func() { <-secondLooked }) }
	second.beforeWrite = func() { onceSecond.Do(func() { looked(); <-firstDone }) }
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); defer looked(); runSecond() }()
	go func() { defer wg.Done(); runFirst(); close(firstDone) }()
	wg.Wait()
}

func journalKinds(t *testing.T, path, kind string) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM sync_events WHERE op_type='comment' AND json_extract(payload,'$.decision.kind')=?`, kind).Scan(&n))
	return n
}

func raiseAs(svc *DecisionService, requestKey, key, question string) (DecisionResult, error) {
	req := baseRequest()
	req.Key, req.Question = key, question
	return svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: requestKey, Request: req})
}

// MTIX-219.46: two processes raise the same request at once. The second
// replays the first instead of writing a second request.
func TestDecisionRaise_TwoProcessesSameRequestKey_OneRequest(t *testing.T) {
	a, b, path := twoProcessBoard(t, DecisionConfig{})
	var ra, rb DecisionResult
	var ea, eb error
	inOrder(t, a, b, func() { ra, ea = raiseAs(a, "rk1", "k1", "Proceed?") }, func() { rb, eb = raiseAs(b, "rk1", "k1", "Proceed?") })
	require.NoError(t, ea)
	require.NoError(t, eb)
	require.Equal(t, 1, journalKinds(t, path, "request"), "one request in the journal")
	require.Equal(t, ra.EventID, rb.EventID, "the second raise replays the first")
	require.False(t, ra.Idempotent)
	require.True(t, rb.Idempotent)
}

// MTIX-219.46: two processes re-ask the same decision key at once with
// different request keys. The second supersedes the first, as run in series.
func TestDecisionRaise_TwoProcessesSameDecisionKey_SecondSupersedes(t *testing.T) {
	a, b, _ := twoProcessBoard(t, DecisionConfig{})
	var ra, rb DecisionResult
	var ea, eb error
	inOrder(t, a, b, func() { ra, ea = raiseAs(a, "rk1", "k1", "First?") }, func() { rb, eb = raiseAs(b, "rk2", "k1", "Second?") })
	require.NoError(t, ea)
	require.NoError(t, eb)
	require.NotEqual(t, ra.EventID, rb.EventID)
	old, err := b.Show(context.Background(), ra.EventID, "founder")
	require.NoError(t, err)
	require.Equal(t, DecisionSuperseded, old.Card.State, "the second re-ask supersedes the first")
	cur, err := b.Show(context.Background(), rb.EventID, "founder")
	require.NoError(t, err)
	require.Equal(t, DecisionOpen, cur.Card.State)
}

// MTIX-219.46: two processes raise at once at a raise_per_hour of 1. The
// second is rate limited, as run in series.
func TestDecisionRaise_TwoProcessesAtRateLimit_SecondRateLimited(t *testing.T) {
	a, b, path := twoProcessBoard(t, DecisionConfig{RaisePerHour: func() int { return 1 }})
	var ea, eb error
	inOrder(t, a, b, func() { _, ea = raiseAs(a, "rk1", "k1", "One?") }, func() { _, eb = raiseAs(b, "rk2", "k2", "Two?") })
	require.NoError(t, ea)
	wantCode(t, eb, DecisionRateLimited)
	require.Equal(t, 1, journalKinds(t, path, "request"))
}

// MTIX-219.46: the asker withdraws while the addressee answers in another
// process. The answer, written second, re-checks the card and is refused
// as withdrawn, as run in series; no answer lands on a withdrawn card.
func TestDecisionAnswer_TwoProcessesWithdrawThenAnswer_AnswerRefused(t *testing.T) {
	a, b, path := twoProcessBoard(t, DecisionConfig{})
	req, err := raiseAs(a, "rk1", "k1", "Proceed?")
	require.NoError(t, err)
	var ew, ea error
	inOrder(t, a, b,
		func() {
			_, ew = a.Withdraw(context.Background(), WithdrawRequest{Ref: req.EventID, Author: "agent-a", RequestKey: "w1", Withdraw: model.DecisionWithdraw{ReasonCode: "moot"}})
		},
		func() { _, ea = ans(b, req.EventID, "founder", "a1", okAnswer("approve")) })
	require.NoError(t, ew)
	wantCode(t, ea, DecisionWithdrawnCode)
	require.Equal(t, 0, journalKinds(t, path, "answer"), "no answer on a withdrawn card")
}

// MTIX-219.46: when the fence moves on every attempt the service stops after
// decisionWriteAttempts and tells the caller to retry.
func TestDecisionWrite_FenceAlwaysMoves_StopsAfterThreeAttempts(t *testing.T) {
	require.Equal(t, 3, decisionWriteAttempts)
	svc, st := newTestDecisionService(t)
	st.fenceAlwaysMoves = true
	_, err := svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "rk1", Request: baseRequest()})
	wantCode(t, err, DecisionCode("BUSY")) // Pin the wire value independently of the constant.
	var de *DecisionError
	require.ErrorAs(t, err, &de)
	require.Equal(t, "retry the command", de.Fix)
	require.Contains(t, de.Msg, "the board changed during all 3 write attempts")
	require.Equal(t, 3, st.writeCalls, "three write attempts, then stop")
}

// MTIX-219.46 r2: the asker re-asks the decision key while the addressee
// answers the old card in another process. The re-ask supersedes the card
// with a new request (not an event on the card), so the answer's fence also
// covers the card's asker. Written second, the answer is refused SUPERSEDED,
// as run in series; no answer lands on a superseded card.
func TestDecisionAnswer_TwoProcessesReaskThenAnswer_AnswerRefused(t *testing.T) {
	a, b, path := twoProcessBoard(t, DecisionConfig{})
	req, err := raiseAs(a, "rk1", "k1", "Proceed?")
	require.NoError(t, err)
	var er, ea error
	inOrder(t, a, b,
		func() { _, er = raiseAs(a, "rk2", "k1", "Proceed now?") },
		func() { _, ea = ans(b, req.EventID, "founder", "a1", okAnswer("approve")) })
	require.NoError(t, er)
	wantCode(t, ea, DecisionSupersededCode)
	require.Equal(t, 0, journalKinds(t, path, "answer"), "no answer on a superseded card")
}

// MTIX-219.46 r2: the addressee sets a card aside while the asker withdraws
// it in another process. Written second, the ack re-checks the card and is
// refused (a withdrawn card cannot be set aside), as run in series.
func TestDecisionSetAside_TwoProcessesWithdrawThenSetAside_Refused(t *testing.T) {
	a, b, path := twoProcessBoard(t, DecisionConfig{})
	req, err := raiseAs(a, "rk1", "k1", "Proceed?")
	require.NoError(t, err)
	var ew, es error
	inOrder(t, a, b,
		func() {
			_, ew = a.Withdraw(context.Background(), WithdrawRequest{Ref: req.EventID, Author: "agent-a", RequestKey: "w1", Withdraw: model.DecisionWithdraw{ReasonCode: "moot"}})
		},
		func() { es = b.SetAside(context.Background(), req.EventID, "founder") })
	require.NoError(t, ew)
	wantCode(t, es, DecisionInvalidInput)
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM decision_acks WHERE kind='set_aside'`).Scan(&n))
	require.Equal(t, 0, n, "no set-aside ack on a withdrawn card")
}

// MTIX-219.46 r2: a second answerer's conflicting answer races the asker's
// applied outcome. The answer is neither by the asker nor by the writer, so
// only the watched card moves the outcome's fence. Written second, the
// outcome sees the conflict and is refused CONFLICTED, as run in series.
func TestDecisionOutcome_TwoProcessesAnswerThenOutcome_Conflicted(t *testing.T) {
	a, b, path := twoProcessBoard(t, DecisionConfig{})
	ctx := context.Background()
	req := baseRequest()
	req.Key, req.Answerers = "k1", []string{"b"}
	raised, err := a.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder", RequestKey: "rk1", Request: req})
	require.NoError(t, err)
	x1, err := ans(a, raised.EventID, "founder", "a1", okAnswer("approve"))
	require.NoError(t, err)
	var eb, eo error
	inOrder(t, b, a,
		func() { _, eb = ans(b, raised.EventID, "b", "a2", okAnswer("amend")) },
		func() {
			_, eo = a.Outcome(ctx, OutcomeRequest{Ref: raised.EventID, Author: "agent-a", RequestKey: "o1", Answer: x1.EventID, Result: "applied"})
		})
	require.NoError(t, eb)
	wantCode(t, eo, DecisionConflictedCode)
	require.Equal(t, 0, journalKinds(t, path, "outcome"), "no applied outcome on a conflicted card")
}

// lookupHookStore runs a hook once, right after the first key lookup or card
// load of a write, so another process can write between the fence token and the
// end of the lookups. beforeWrite cannot show that: it runs after both.
type lookupHookStore struct {
	DecisionStore
	onFind, onLoad func()
}

func (s *lookupHookStore) FindDecisionByKey(ctx context.Context, author, key string) ([]DecisionKeyHit, error) {
	hits, err := s.DecisionStore.FindDecisionByKey(ctx, author, key)
	if hook := s.onFind; hook != nil {
		s.onFind = nil
		hook()
	}
	return hits, err
}

func (s *lookupHookStore) LoadDecision(ctx context.Context, id string) (DecisionRecord, error) {
	rec, err := s.DecisionStore.LoadDecision(ctx, id)
	if hook := s.onLoad; hook != nil {
		s.onLoad = nil
		hook()
	}
	return rec, err
}

// MTIX-219.46: the raise takes its fence token before its lookups. A request
// written by another process right after the key lookup moves the fence, so the
// raise replays it. A token taken after the lookups would cover that request
// and let a second one through. The decision key is empty on purpose: with one,
// the lookup of current requests, which runs after the hook, would find the
// other request and return it whatever the token says.
func TestDecisionRaise_OtherProcessRaisesDuringLookups_Replays(t *testing.T) {
	a, b, path := twoProcessBoard(t, DecisionConfig{})
	var rb DecisionResult
	var eb error
	a.store = &lookupHookStore{DecisionStore: a.store, onFind: func() { rb, eb = raiseAs(b, "rk1", "", "Proceed?") }}
	ra, ea := raiseAs(a, "rk1", "", "Proceed?")
	require.NoError(t, eb)
	require.NoError(t, ea)
	require.Equal(t, 1, journalKinds(t, path, "request"), "one request in the journal")
	require.Equal(t, rb.EventID, ra.EventID)
	require.True(t, ra.Idempotent)
}

// MTIX-219.46: the same for a write on a card: a withdraw that lands right
// after the card was loaded is seen, and the answer is refused.
func TestDecisionAnswer_OtherProcessWithdrawsDuringLookups_Refused(t *testing.T) {
	a, b, path := twoProcessBoard(t, DecisionConfig{})
	req, err := raiseAs(a, "rk1", "k1", "Proceed?")
	require.NoError(t, err)
	var ew error
	a.store = &lookupHookStore{DecisionStore: a.store, onLoad: func() {
		_, ew = b.Withdraw(context.Background(), WithdrawRequest{Ref: req.EventID, Author: "agent-a", RequestKey: "w1", Withdraw: model.DecisionWithdraw{ReasonCode: "moot"}})
	}}
	_, ea := ans(a, req.EventID, "founder", "a1", okAnswer("approve"))
	require.NoError(t, ew)
	wantCode(t, ea, DecisionWithdrawnCode)
	require.Equal(t, 0, journalKinds(t, path, "answer"), "no answer on a withdrawn card")
}

// MTIX-219.16 review F4: a write that cannot catch up the index, or cannot read
// its fence, stops with that cause and writes nothing.
func TestDecisionWrite_CatchUpOrFenceUnreadable_StopsBeforeWriting(t *testing.T) {
	for _, tc := range []struct{ name, damage, want string }{
		{"catch-up", `DROP TABLE decision_events`, "catch up decision index"},
		{"fence", `ALTER TABLE decision_index_meta RENAME COLUMN rebuilt_at TO rebuilt_gone`, "read decision fence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, path := twoProcessBoard(t, DecisionConfig{})
			_, err := raiseAs(a, "rk1", "k1", "One?")
			require.NoError(t, err)
			db, err := sql.Open("sqlite", path)
			require.NoError(t, err)
			_, err = db.ExecContext(t.Context(), tc.damage)
			require.NoError(t, err)
			require.NoError(t, db.Close())

			_, err = raiseAs(a, "rk2", "k2", "Two?")
			require.ErrorContains(t, err, tc.want)
			require.Equal(t, 1, journalKinds(t, path, "request"), "nothing was written")
		})
	}
}
