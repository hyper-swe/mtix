// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// MTIX-219.13 (ADR-008 section 3.4 rule 4): supersede cycles inside the seeded
// multi-replica simulation. The service cannot write a cycle (a request names
// only requests that already exist), but a journal from a hostile or buggy
// writer can, so these requests are built by hand from a real request event.
// Each replica receives them in its own shuffled, duplicated, dropped and
// crashed order. At quiescence every replica must show the same cards, a
// rebuilt index must show them again, and the cards must carry the documented
// outcome: an edge inside a cycle marks its target KeyConflict and supersedes
// nothing; an edge from outside a cycle supersedes its target; a request that
// names itself is ignored.

// simCycle is one hand-built request: its name and the names it supersedes.
type simCycle struct {
	name       string
	supersedes []string
}

// The graph: a 2-cycle (A, B), F outside the cycle superseding A, and G naming
// itself. F also enters the three-request cycle at C.
var simCycleGraph = []simCycle{
	{"A", []string{"B"}}, {"B", []string{"A"}},
	{"C", []string{"D"}}, {"D", []string{"E"}}, {"E", []string{"C"}},
	{"F", []string{"A", "C"}},
	{"G", []string{"G"}},
}

// simCycleOutcome is the card each request must show at quiescence.
var simCycleOutcome = map[string]struct {
	state       DecisionState
	keyConflict bool
}{
	"A": {DecisionSuperseded, true}, // in the 2-cycle, and F supersedes it from outside
	"B": {DecisionOpen, true},
	"C": {DecisionSuperseded, true}, "D": {DecisionOpen, true}, "E": {DecisionOpen, true},
	"F": {DecisionOpen, false},
	"G": {DecisionOpen, false},
}

// cycleEvent clones the request event tmpl as a new request with event id id,
// the question name and the given supersedes ids.
func cycleEvent(t *testing.T, tmpl *model.SyncEvent, id, name string, supersedes []string) *model.SyncEvent {
	t.Helper()
	var payload map[string]any
	require.NoError(t, json.Unmarshal(tmpl.Payload, &payload))
	annotation, ok := payload["annotation"].(map[string]any)
	require.True(t, ok, "the template carries an annotation")
	decision, ok := payload["decision"].(map[string]any)
	require.True(t, ok, "the template carries a decision")
	annotation["id"] = id
	decision["question"] = name + "?"
	decision["request_key"] = "cycle-" + name
	decision["supersedes"] = supersedes
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	ev := *tmpl
	ev.EventID, ev.Payload = id, raw
	return &ev
}

// cycleWorld builds the replicas, the ticket and the hand-built cycle requests,
// and returns the decision ids by name and every event keyed by id. Only the
// ticket and the template request (which r0 wrote) start on a replica.
func cycleWorld(t *testing.T) (reps []*simReplica, byName map[string]string, all map[string]*model.SyncEvent) {
	t.Helper()
	reps, _, _ = simWorld(t, rand.New(rand.NewSource(0)))
	tmplRes, err := reps[0].svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: simTicket, To: "founder",
		RequestKey: "cycle-template", Request: simRequest("template?", "")})
	require.NoError(t, err)
	all = map[string]*model.SyncEvent{}
	var tmpl *model.SyncEvent
	for _, rep := range reps {
		for _, ev := range rep.emitted(t) {
			all[ev.EventID] = ev
			rep.got[ev.EventID] = true
			if ev.EventID == tmplRes.EventID {
				tmpl = ev
			}
		}
	}
	require.NotNil(t, tmpl)
	byName = map[string]string{}
	for i, c := range simCycleGraph {
		byName[c.name] = fmt.Sprintf("019b76da-a800-7000-8000-%012x", i+1)
	}
	for _, c := range simCycleGraph {
		sup := make([]string, 0, len(c.supersedes))
		for _, s := range c.supersedes {
			sup = append(sup, byName[s])
		}
		ev := cycleEvent(t, tmpl, byName[c.name], c.name, sup)
		all[ev.EventID] = ev
	}
	return reps, byName, all
}

func TestDecisionSim_SupersedeCycles(t *testing.T) {
	for seed := int64(1); seed <= 10; seed++ {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			reps, byName, all := cycleWorld(t)
			simExchange(t, rand.New(rand.NewSource(seed)), reps, all)

			ids := make([]string, 0, len(byName))
			for _, id := range byName {
				ids = append(ids, id)
			}
			for _, rep := range reps {
				for name, id := range byName {
					got := showOutcome(t, rep.svc, id)
					o := simCycleOutcome[name]
					require.Equal(t, cardOutcome{o.state, o.keyConflict}, got, name)
				}
			}
			want := reps[0].fingerprint(t, ids)
			for _, rep := range reps[1:] {
				require.Equal(t, want, rep.fingerprint(t, ids), "replica %s diverged (seed %d)", rep.name, seed)
			}
			for _, rep := range reps {
				require.NoError(t, rep.st.ReindexDecisions(context.Background()))
				require.Equal(t, want, rep.fingerprint(t, ids), "replica %s differs after reindex (seed %d)", rep.name, seed)
				for name, id := range byName {
					v, err := rep.svc.Show(context.Background(), id, "")
					require.NoError(t, err)
					o := simCycleOutcome[name]
					require.Equal(t, o.state, v.Card.State, "replica %s request %s state (seed %d)", rep.name, name, seed)
					require.Equal(t, o.keyConflict, v.Card.KeyConflict, "replica %s request %s key conflict (seed %d)", rep.name, name, seed)
				}
			}
		})
	}
}
