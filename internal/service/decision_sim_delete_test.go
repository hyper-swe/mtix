// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"fmt"
	"math/rand"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// MTIX-219.13 (ADR-008 section 3.5): ticket deletes inside the seeded
// simulation, with and without cascade. Decisions sit on a small tree:
//
//	MTIX-1
//	├── MTIX-1.1      deleted with cascade on r1
//	│   └── MTIX-1.1.1
//	└── MTIX-1.2      deleted without cascade on r2
//	    └── MTIX-1.2.1
//
// While the deletes happen, r0 (which has not seen them) answers the decisions
// on both grandchildren. A cascade delete closes the decisions on its root and
// on every descendant; a delete without cascade closes only the decisions on
// the deleted ticket itself. Every replica must fold the same cards, again
// after a rebuilt index, under the same faulty schedule as TestDecisionSim.
// r1 ran the cascade, so it has lost MTIX-1.1.1 before r0's answer there can
// arrive and always quarantines it. A cascade also emits one delete event per
// descendant, so r2 quarantines the answer exactly when the delete of
// MTIX-1.1.1 reaches it first. No other event is held.

// simDeleteTicket names one ticket of the tree and whether its decision ends
// closed as ticket_deleted.
type simDeleteTicket struct {
	id, parent string
	deleted    bool
}

var simDeleteTree = []simDeleteTicket{
	{"MTIX-1", "", false},
	{"MTIX-1.1", "MTIX-1", true},     // the cascade root
	{"MTIX-1.1.1", "MTIX-1.1", true}, // under the cascade
	{"MTIX-1.2", "MTIX-1", true},     // deleted without cascade
	{"MTIX-1.2.1", "MTIX-1.2", false},
}

// simDeleteWorld builds the tree on r0, raises one decision on every ticket,
// delivers all of it, then runs the concurrent deletes and answers. It returns
// the decision ids in simDeleteTree order.
func simDeleteWorld(t *testing.T, rng *rand.Rand) (reps []*simReplica, ids []string, all map[string]*model.SyncEvent) {
	t.Helper()
	ctx := context.Background()
	reps = []*simReplica{newSimReplica(t, "r0"), newSimReplica(t, "r1"), newSimReplica(t, "r2")}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tk := range simDeleteTree {
		require.NoError(t, reps[0].st.CreateNode(ctx, &model.Node{ID: tk.id, ParentID: tk.parent, Project: "MTIX", Title: "t " + tk.id,
			Status: model.StatusOpen, NodeType: model.NodeTypeIssue, Priority: model.PriorityMedium, Weight: 1, CreatedAt: now, UpdatedAt: now, ContentHash: "h"}))
	}
	for i, tk := range simDeleteTree {
		res, err := reps[0].svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: tk.id, To: "founder",
			RequestKey: fmt.Sprintf("del-%d", i), Request: simRequest("on "+tk.id+"?", "")})
		require.NoError(t, err)
		ids = append(ids, res.DecisionID)
	}
	for _, ev := range reps[0].emitted(t) {
		for _, to := range reps[1:] {
			require.NoError(t, to.deliver(ev, false))
		}
		reps[0].got[ev.EventID] = true
	}

	// Concurrent, no delivery between: the two deletes, and answers on r0 to
	// the decisions under each deleted ticket.
	require.NoError(t, reps[1].st.DeleteNode(ctx, "MTIX-1.1", true, "agent-b"))
	require.NoError(t, reps[2].st.DeleteNode(ctx, "MTIX-1.2", false, "agent-c"))
	pick := func(opts ...string) string { return opts[rng.Intn(len(opts))] }
	for _, i := range []int{2, 4} { // MTIX-1.1.1 and MTIX-1.2.1
		_, err := reps[0].svc.Answer(ctx, AnswerRequest{Ref: ids[i], Author: "agent-b", RequestKey: fmt.Sprintf("ans-%d", i), Answer: simAnswer(pick("approve", "directive"))})
		require.NoError(t, err)
	}

	all = map[string]*model.SyncEvent{}
	for _, rep := range reps {
		for _, ev := range rep.emitted(t) {
			all[ev.EventID] = ev
			rep.got[ev.EventID] = true
		}
	}
	return reps, ids, all
}

// simEventOn returns the id of the one event of kind op on ticket node.
func simEventOn(t *testing.T, all map[string]*model.SyncEvent, op model.OpType, node string) (found string) {
	t.Helper()
	for id, ev := range all {
		if ev.OpType == op && ev.NodeID == node && ev.AuthorID == "agent-b" {
			require.Empty(t, found, "one %s on %s", op, node)
			found = id
		}
	}
	require.NotEmpty(t, found, "%s on %s", op, node)
	return found
}

// simCheckLateAnswer asserts where r0's answer on MTIX-1.1.1 (decision ref) was
// quarantined: always on r1, on r2 only if the delete got there first, never on
// r0. A replica that holds it has the delete and not the answer.
func simCheckLateAnswer(t *testing.T, reps []*simReplica, all map[string]*model.SyncEvent, ref string) {
	t.Helper()
	answer := simEventOn(t, all, model.OpComment, "MTIX-1.1.1")
	del := simEventOn(t, all, model.OpDelete, "MTIX-1.1.1")
	for i, rep := range reps {
		refusal := rep.held[answer]
		switch i {
		case 0:
			require.Nil(t, refusal, "r0 wrote the answer")
		case 1:
			require.Error(t, refusal, "r1 ran the cascade")
		}
		v, err := rep.svc.Show(context.Background(), ref, "")
		require.NoError(t, err)
		if refusal == nil {
			require.Empty(t, rep.held, "replica %s holds nothing", rep.name)
			require.Len(t, v.Answers, 1, "replica %s took the answer", rep.name)
			if i == 2 {
				at, deleted := slices.Index(rep.applied, answer), slices.Index(rep.applied, del)
				require.GreaterOrEqual(t, at, 0, "r2 applied the answer")
				require.Less(t, at, deleted, "r2 took the answer only before the delete")
			}
			continue
		}
		require.Len(t, rep.held, 1, "replica %s holds only the answer", rep.name)
		require.ErrorIs(t, refusal, model.ErrNotFound)
		require.ErrorContains(t, refusal, "node MTIX-1.1.1 (uid=")
		require.True(t, rep.got[del], "replica %s holds the delete", rep.name)
		require.Empty(t, v.Answers, "replica %s: the answer never reached the journal", rep.name)
	}
}

func TestDecisionSim_Deletes(t *testing.T) {
	for seed := int64(1); seed <= 10; seed++ {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			reps, ids, all := simDeleteWorld(t, rng)
			simExchange(t, rng, reps, all)
			simCheckLateAnswer(t, reps, all, ids[2])
			for _, rep := range reps {
				for i, tk := range simDeleteTree {
					v, err := rep.svc.Show(context.Background(), ids[i], "")
					require.NoError(t, err)
					if tk.deleted {
						require.Equal(t, DecisionInvalid, v.Card.State, "replica %s: decision on %s (seed %d)", rep.name, tk.id, seed)
						require.Equal(t, "ticket_deleted", v.Card.InvalidReason, "replica %s: decision on %s (seed %d)", rep.name, tk.id, seed)
						continue
					}
					require.NotEqual(t, DecisionInvalid, v.Card.State, "replica %s: decision on %s stays live (seed %d)", rep.name, tk.id, seed)
				}
			}
			want := reps[0].fingerprint(t, ids)
			for _, rep := range reps[1:] {
				require.Equal(t, want, rep.fingerprint(t, ids), "replica %s diverged (seed %d)", rep.name, seed)
			}
			for _, rep := range reps {
				require.NoError(t, rep.st.ReindexDecisions(context.Background()))
				require.Equal(t, want, rep.fingerprint(t, ids), "replica %s differs after reindex (seed %d)", rep.name, seed)
			}
		})
	}
}
