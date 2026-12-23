// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"path/filepath"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// MTIX-219.13 (ADR-008 A8): decisions inside a seeded multi-replica
// simulation. Three replicas, each a real SQLite store with a real
// DecisionService, raise, answer, withdraw and supersede concurrently. Events
// then cross between replicas under a seeded schedule that shuffles, duplicates,
// drops, and crashes between the journal insert and the index write (the apply
// transaction rolls back). At quiescence every replica must show the same
// cards, and a rebuilt index must show them again (ADR-008 section 3.4 fold
// purity, ADR-006 I1). A failing seed is reproducible: run
// `go test -run 'TestDecisionSim/seed-N'`.

const simTicket = "MTIX-1"

// simChainKey is the decision key A and C share, so C supersedes A.
const simChainKey = "sim-chain"

type simReplica struct {
	name string
	st   *sqlite.Store
	svc  *DecisionService
	got  map[string]bool // event ids this replica holds
	// held are the events this replica refused because it had deleted their
	// ticket. A pull quarantines such an event and retries it on every sync
	// (ADR-008 section 3.5), so the exchange keeps offering it.
	held map[string]error
	// applied lists the delivered events in the order they first applied.
	applied []string
}

func newSimReplica(t *testing.T, name string) *simReplica {
	t.Helper()
	st, err := sqlite.New(filepath.Join(t.TempDir(), name+".db"), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	var tick atomic.Int64
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	svc, err := NewDecisionService(NewSQLiteDecisionStore(st), DecisionConfig{
		Now: func() time.Time { return base.Add(time.Duration(tick.Add(1)) * time.Second) },
	})
	require.NoError(t, err)
	return &simReplica{name: name, st: st, svc: svc, got: map[string]bool{}, held: map[string]error{}}
}

// simRequest is an any-answerable request, so agents on any replica may answer.
// key is the decision key: Raise ignores a caller's supersedes and makes a new
// request supersede the open requests of the same asker and key (ADR-008
// section 4.5), so a shared key is how the sim builds a supersede chain.
func simRequest(question, key string) model.DecisionRequest {
	r := baseRequest()
	r.Question = question
	r.AnswerableBy = "any"
	r.Answerers = []string{"agent-b", "agent-c"}
	r.Links = nil
	r.Key = key
	return r
}

func simAnswer(option string) model.DecisionAnswer {
	return model.DecisionAnswer{Option: option, InputValue: inputFor(option), Note: "n", Decider: model.DecisionActor{Kind: "agent"}, Channel: "mcp"}
}

// emitted returns every event the replica itself wrote, in write order.
func (r *simReplica) emitted(t *testing.T) []*model.SyncEvent {
	t.Helper()
	evs, err := r.st.ReadPendingEvents(context.Background(), 10000)
	require.NoError(t, err)
	return evs
}

// deliver applies one event in its own transaction. crash makes the
// transaction fail after the journal insert (and so after the index write
// inside it), before commit. TestDecisionSim_IndexFault checks the earlier window.
func (r *simReplica) deliver(ev *model.SyncEvent, crash bool) error {
	err := r.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		if err := sqlite.IdempotentApply(context.Background(), tx, ev); err != nil {
			return err
		}
		if crash {
			return errSimCrash
		}
		return nil
	})
	if err == nil {
		if !r.got[ev.EventID] {
			r.applied = append(r.applied, ev.EventID)
		}
		r.got[ev.EventID] = true
	}
	return err
}

var errSimCrash = errors.New("sim: crash before commit")

// quarantined records ev as held when err is the one refusal the sim expects a
// pull to quarantine: a comment (the carrier of an answer) whose ticket is not
// live on this replica. Any other failure is left to the caller to report.
func (r *simReplica) quarantined(ev *model.SyncEvent, err error) bool {
	if ev.OpType != model.OpComment || !errors.Is(err, model.ErrNotFound) {
		return false
	}
	r.held[ev.EventID] = err
	return true
}

// fingerprint renders every decision card the replica can see as one string,
// independent of local insertion order.
func (r *simReplica) fingerprint(t *testing.T, ids []string) string {
	t.Helper()
	type row struct {
		ID      string
		Request any
		Card    any
		Answers any
	}
	out := make([]row, 0, len(ids))
	for _, id := range ids {
		v, err := r.svc.Show(context.Background(), id, "")
		require.NoError(t, err, "%s show %s", r.name, id)
		var answers any = v.Answers
		if v.Card.TicketDeleted {
			// A replica that deleted the ticket quarantines a late answer, so
			// only the card, not the answer list, has to agree (section 3.5).
			answers = nil
		}
		out = append(out, row{ID: v.ID, Request: v.Request, Card: v.Card, Answers: answers})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	// List reads the index columns, which Show does not compare, so the list
	// the addressee sees is part of the fingerprint too.
	page, err := r.svc.List(context.Background(), "founder", DecisionFilter{Limit: 200})
	require.NoError(t, err, "%s list", r.name)
	require.Empty(t, page.Next, "%s: the sim fits one page", r.name)
	listed := make([]row, 0, len(page.Views))
	for _, v := range page.Views {
		listed = append(listed, row{ID: v.ID, Card: v.Card})
	}
	sort.Slice(listed, func(i, j int) bool { return listed[i].ID < listed[j].ID })
	raw, err := json.Marshal(struct{ Show, List []row }{out, listed})
	require.NoError(t, err)
	return string(raw)
}

// simWorld builds the replicas and the concurrent workload, and returns the
// decision ids and every emitted event keyed by id.
func simWorld(t *testing.T, rng *rand.Rand) (reps []*simReplica, ids []string, all map[string]*model.SyncEvent) {
	t.Helper()
	ctx := context.Background()
	reps = []*simReplica{newSimReplica(t, "r0"), newSimReplica(t, "r1"), newSimReplica(t, "r2")}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, reps[0].st.CreateNode(ctx, &model.Node{ID: simTicket, Project: "MTIX", Title: "t", Status: model.StatusOpen,
		NodeType: model.NodeTypeEpic, Priority: model.PriorityMedium, Weight: 1, CreatedAt: now, UpdatedAt: now, ContentHash: "h"}))

	// Phase 1 on r0 only: two requests and a supersede chain (C replaces A).
	raise := func(rep *simReplica, key, q, decisionKey string) DecisionResult {
		res, err := rep.svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: simTicket, To: "founder", RequestKey: key, Request: simRequest(q, decisionKey)})
		require.NoError(t, err)
		return res
	}
	a := raise(reps[0], "k-a", "A?", simChainKey)
	b := raise(reps[0], "k-b", "B?", "")
	// Everyone sees the ticket and the first two requests.
	simInitialSync(t, reps)

	// Phase 2, concurrent (no delivery between): the races the ticket names.
	pick := func(opts ...string) string { return opts[rng.Intn(len(opts))] }
	_, err := reps[1].svc.Answer(ctx, AnswerRequest{Ref: a.DecisionID, Author: "agent-b", RequestKey: "ans-b", Answer: simAnswer(pick("approve", "directive"))})
	require.NoError(t, err) // concurrent answers to A ...
	_, err = reps[2].svc.Answer(ctx, AnswerRequest{Ref: a.DecisionID, Author: "agent-c", RequestKey: "ans-c", Answer: simAnswer(pick("approve", "amend"))})
	require.NoError(t, err)
	_, err = reps[0].svc.Withdraw(ctx, WithdrawRequest{Ref: b.DecisionID, Author: "agent-a", RequestKey: "wd-b", Withdraw: model.DecisionWithdraw{Reason: "not needed"}})
	require.NoError(t, err) // ... a withdraw racing an answer to B
	_, err = reps[1].svc.Answer(ctx, AnswerRequest{Ref: b.DecisionID, Author: "agent-b", RequestKey: "ans-b2", Answer: simAnswer("approve")})
	require.NoError(t, err)
	// Supersede chain: r0 still sees A open (the answers are elsewhere), so C,
	// raised with A's key, names A in its supersedes.
	c := raise(reps[0], "k-c", "C replaces A?", simChainKey)
	d := raise(reps[0], "k-d", "D replaces C?", simChainKey)
	// A duplicate pair: the same asker and key raised on another replica with a
	// different payload, before either has seen the other.
	original := raise(reps[0], "k-dup", "first payload?", "")
	dup := raise(reps[2], "k-dup", "same key, different payload", "")

	all = map[string]*model.SyncEvent{}
	for _, rep := range reps {
		for _, ev := range rep.emitted(t) {
			all[ev.EventID] = ev
			rep.got[ev.EventID] = true
		}
	}
	return reps, []string{a.DecisionID, b.DecisionID, c.DecisionID, original.DecisionID, dup.DecisionID, d.DecisionID}, all
}

// offer delivers ev under one roll of the schedule: under 15 it is dropped,
// under 30 it crashes between insert and index, under 45 it is duplicated.
// A refusal by a replica that deleted the ticket holds the event instead.
func (r *simReplica) offer(t *testing.T, ev *model.SyncEvent, roll int) {
	t.Helper()
	if roll < 15 {
		return
	}
	crash := roll < 30
	err := r.deliver(ev, crash)
	if r.quarantined(ev, err) {
		return
	}
	if crash {
		require.ErrorIs(t, err, errSimCrash)
		require.False(t, r.got[ev.EventID])
		return
	}
	require.NoError(t, err)
	if roll < 45 {
		require.NoError(t, r.deliver(ev, false))
	}
}

// simExchange delivers every event to every replica under the seeded schedule.
// Each round a replica receives its missing events in a random order; some
// deliveries are dropped, some crash after the insert, some are repeated.
// The last rounds are fault free, so quiescence is reached.
func simExchange(t *testing.T, rng *rand.Rand, reps []*simReplica, all map[string]*model.SyncEvent) {
	t.Helper()
	order := make([]string, 0, len(all))
	for id := range all {
		order = append(order, id)
	}
	roles := map[string]string{}
	for id, e := range all {
		var p struct {
			Decision struct {
				Key      string `json:"request_key"`
				Question string `json:"question"`
			} `json:"decision"`
		}
		require.NoError(t, json.Unmarshal(e.Payload, &p))
		roles[id] = fmt.Sprintf("%s/%s/%s/%s/%s", e.NodeID, e.OpType, e.AuthorID, p.Decision.Key, p.Decision.Question)
	}
	sort.Slice(order, func(i, j int) bool { return roles[order[i]] < roles[order[j]] })
	const rounds = 12
	for round := 0; round < rounds; round++ {
		faulty := round < rounds-2
		for _, rep := range reps {
			missing := []string{}
			for _, id := range order {
				if !rep.got[id] {
					missing = append(missing, id)
				}
			}
			rng.Shuffle(len(missing), func(i, j int) { missing[i], missing[j] = missing[j], missing[i] })
			for _, id := range missing {
				roll := rng.Intn(100)
				if !faulty {
					roll = 100 // the last rounds are fault free
				}
				rep.offer(t, all[id], roll)
			}
		}
	}
	for _, rep := range reps {
		for id := range all {
			require.True(t, rep.got[id] != (rep.held[id] != nil), "%s: %s is applied or held, not both, not neither", rep.name, id)
		}
	}
}

func TestDecisionSim(t *testing.T) {
	for seed := int64(1); seed <= 20; seed++ {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			reps, ids, all := simWorld(t, rng)
			simExchange(t, rng, reps, all)

			want := reps[0].fingerprint(t, ids)
			for _, rep := range reps[1:] {
				require.Equal(t, want, rep.fingerprint(t, ids), "replica %s diverged (seed %d)", rep.name, seed)
			}
			for _, rep := range reps {
				require.Empty(t, rep.held, "replica %s: nothing is deleted (seed %d)", rep.name, seed)
			}
			// The chain is real: C supersedes A, whose concurrent answers do not apply it.
			for _, rep := range reps {
				checkSimRaces(t, rep, ids)
				v, err := rep.svc.Show(context.Background(), ids[0], "")
				require.NoError(t, err)
				require.Equal(t, DecisionSuperseded, v.Card.State, "replica %s: C supersedes A (seed %d)", rep.name, seed)
			}
			// The incrementally built index equals a rebuilt one.
			for _, rep := range reps {
				require.NoError(t, rep.st.ReindexDecisions(context.Background()))
				require.Equal(t, want, rep.fingerprint(t, ids), "replica %s differs after reindex (seed %d)", rep.name, seed)
			}
		})
	}
}

// The checker has teeth: a replica that misses one answer shows a different card.
func TestDecisionSim_DetectsDivergence(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	reps, ids, all := simWorld(t, rng)
	var skipped string
	for id, ev := range all {
		if ev.AuthorID == "agent-c" {
			skipped = id
		}
	}
	require.NotEmpty(t, skipped)
	for _, rep := range reps {
		for id, ev := range all {
			if id == skipped && rep != reps[2] {
				continue // everyone except its author misses the answer
			}
			if !rep.got[id] {
				require.NoError(t, rep.deliver(ev, false))
			}
		}
	}
	require.NotEqual(t, reps[0].fingerprint(t, ids), reps[2].fingerprint(t, ids))
}

func simInitialSync(t *testing.T, reps []*simReplica) {
	from := reps[0]
	for _, ev := range from.emitted(t) {
		for _, to := range reps {
			if to != from && !to.got[ev.EventID] {
				require.NoError(t, to.deliver(ev, false))
			}
		}
		from.got[ev.EventID] = true
	}
}
