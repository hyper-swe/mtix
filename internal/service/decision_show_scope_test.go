// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// raiseScope raises n requests by one asker on MTIX-1 under one key (keyless
// when key is ""), so all n share one ADR-008 scope.
func raiseScope(t *testing.T, svc *DecisionService, key string, n int) []string {
	t.Helper()
	ids := make([]string, n)
	for i := range ids {
		req := baseRequest()
		req.Question = fmt.Sprintf("Merge it, take %d?", i)
		req.Key = key
		res, err := svc.Raise(context.Background(), RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "founder",
			RequestKey: fmt.Sprintf("rk-%s-%d", key, i), Request: req})
		require.NoError(t, err)
		ids[i] = res.EventID
	}
	return ids
}

// setSupersedes rewrites the supersedes list of request id in the journal, as a
// hostile or buggy writer could have written it: the service never names a
// request that does not exist yet, so a cycle cannot be raised through it.
func setSupersedes(t *testing.T, st *sqlite.Store, id string, targets []string) {
	t.Helper()
	if targets == nil {
		targets = []string{}
	}
	raw, err := json.Marshal(targets)
	require.NoError(t, err)
	_, err = st.WriteDB().ExecContext(context.Background(),
		`UPDATE sync_events SET payload = json_set(payload, '$.decision.supersedes', json(?)) WHERE event_id = ?`, string(raw), id)
	require.NoError(t, err)
}

// fullJournalCards folds every decision event of the journal at once: the
// reference every per-decision Show must agree with (ADR-008 section 3.4).
func fullJournalCards(t *testing.T, st *sqlite.Store) map[string]DecisionFoldCard {
	t.Helper()
	rows, err := st.WriteDB().QueryContext(context.Background(), `SELECT e.event_id, e.author_id, e.payload
		FROM sync_events e JOIN decision_events d ON d.event_id = e.event_id ORDER BY e.rowid`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var events []DecisionFoldEvent
	for rows.Next() {
		var id, author, payload string
		require.NoError(t, rows.Scan(&id, &author, &payload))
		var body struct {
			To       string          `json:"to"`
			Decision json.RawMessage `json:"decision"`
		}
		require.NoError(t, json.Unmarshal([]byte(payload), &body))
		d, derr := model.DecodeDecision(body.Decision, author, false)
		events = append(events, NewDecisionFoldEvent(model.SyncEvent{EventID: id, AuthorID: author}, body.To, d, derr))
	}
	require.NoError(t, rows.Err())
	return FoldDecisions(events, nil)
}

type cardOutcome struct {
	State       DecisionState
	KeyConflict bool
}

func showOutcome(t *testing.T, svc *DecisionService, id string) cardOutcome {
	t.Helper()
	v, err := svc.Show(context.Background(), id, "")
	require.NoError(t, err)
	return cardOutcome{v.Card.State, v.Card.KeyConflict}
}

// MTIX-219.41: in C->D->E->C (each supersedes the next) with F->C from outside,
// the cycle supersedes nothing (ADR-008 section 3.4 rule 4): C is superseded by
// F, and every cycle member carries KeyConflict. Show of each member must say
// so, not fold the far edge E->C as an outside superseder.
func TestDecisionShow_SupersedeThreeCycle_AgreesWithTheFullJournalFold(t *testing.T) {
	for _, key := range []string{"k", ""} {
		t.Run("key="+key, func(t *testing.T) {
			svc, st := realDecisionService(t, DecisionConfig{})
			ids := raiseScope(t, svc, key, 4)
			c, d, e, f := ids[0], ids[1], ids[2], ids[3]
			setSupersedes(t, st, c, []string{d})
			setSupersedes(t, st, d, []string{e})
			setSupersedes(t, st, e, []string{c})
			setSupersedes(t, st, f, []string{c})

			full := fullJournalCards(t, st)
			assert.Equal(t, DecisionSuperseded, full[c].State, "reference: C is superseded by F")
			for _, id := range []string{c, d, e} {
				assert.True(t, full[id].KeyConflict, "reference: a cycle member conflicts")
			}
			assert.Equal(t, DecisionOpen, full[d].State)
			assert.Equal(t, DecisionOpen, full[e].State)
			for name, id := range map[string]string{"C": c, "D": d, "E": e, "F": f} {
				assert.Equal(t, cardOutcome{full[id].State, full[id].KeyConflict}, showOutcome(t, svc, id), name)
			}
		})
	}
}

// Show agrees with FoldDecisions over the whole journal for every directed
// supersedes graph on four requests of one scope, self-edges excluded: 4096
// graphs, which covers every graph of up to four nodes (MTIX-219.41).
//
// Built without -race the test checks all 4096. Under -race check one graph
// per isomorphism class: the graph whose edge mask is the smallest of its 24
// relabelings (218 classes). That covers every graph only if the classes
// partition the 4096 and each class has exactly one representative, which
// TestDecisionGraphClasses_CoverAll4096Graphs checks by enumeration. Whether
// relabeling changes the outcome is not assumed: the non-race run checks every graph.
func TestDecisionShow_EveryFourRequestGraph_AgreesWithTheFullJournalFold(t *testing.T) {
	if testing.Short() {
		t.Skip("store-backed graph sweep")
	}
	for _, key := range []string{"k", ""} {
		t.Run("key="+key, func(t *testing.T) {
			svc, st := realDecisionService(t, DecisionConfig{})
			ids := raiseScope(t, svc, key, 4)
			edges := graphEdges(len(ids))
			perms := permutations(len(ids))
			tested := 0
			for mask := 0; mask < 1<<len(edges); mask++ {
				if raceEnabled && !canonicalGraph(mask, edges, perms) {
					continue
				}
				tested++
				targets := make([][]string, len(ids))
				for i, ed := range edges {
					if mask&(1<<i) != 0 {
						targets[ed.from] = append(targets[ed.from], ids[ed.to])
					}
				}
				for i, id := range ids {
					setSupersedes(t, st, id, targets[i])
				}
				full := fullJournalCards(t, st)
				for i, id := range ids {
					want := cardOutcome{full[id].State, full[id].KeyConflict}
					if got := showOutcome(t, svc, id); got != want {
						t.Fatalf("graph %012b, request %d: Show %+v, full journal fold %+v", mask, i, got, want)
					}
				}
			}
			want := 1 << len(edges)
			if raceEnabled {
				want = 218
			}
			require.Equal(t, want, tested)
		})
	}
}

// The events that close another request of the scope reach the fold too: with
// one of two same-key requests withdrawn, the other is the only open one and
// carries no key conflict (MTIX-219.41).
func TestDecisionShow_SameKeyRequestWithdrawn_NoKeyConflict(t *testing.T) {
	svc, st := realDecisionService(t, DecisionConfig{})
	ids := raiseScope(t, svc, "k", 2)
	setSupersedes(t, st, ids[1], nil) // two unrelated requests under one key
	require.Equal(t, cardOutcome{DecisionOpen, true}, showOutcome(t, svc, ids[1]), "two open requests under one key conflict")
	_, err := svc.Withdraw(context.Background(), WithdrawRequest{Ref: ids[0], Author: "agent-a", RequestKey: "w0",
		Withdraw: model.DecisionWithdraw{ReasonCode: "no_longer_needed"}})
	require.NoError(t, err)
	full := fullJournalCards(t, st)
	require.Equal(t, DecisionWithdrawn, full[ids[0]].State)
	assert.Equal(t, cardOutcome{full[ids[1]].State, full[ids[1]].KeyConflict}, showOutcome(t, svc, ids[1]))
	assert.Equal(t, cardOutcome{DecisionOpen, false}, showOutcome(t, svc, ids[1]))
}

type graphEdge struct{ from, to int }

// graphEdges lists the directed edges on n nodes without self-edges; bit i of
// a mask is edges[i].
func graphEdges(n int) []graphEdge {
	var edges []graphEdge
	for a := 0; a < n; a++ {
		for b := 0; b < n; b++ {
			if a != b {
				edges = append(edges, graphEdge{a, b})
			}
		}
	}
	return edges
}

// permutations lists every ordering of 0..n-1.
func permutations(n int) [][]int {
	if n == 0 {
		return [][]int{{}}
	}
	var out [][]int
	for _, p := range permutations(n - 1) {
		for i := 0; i <= len(p); i++ {
			out = append(out, append(append(append([]int{}, p[:i]...), n-1), p[i:]...))
		}
	}
	return out
}

// relabel returns the mask of the graph mask with node v renamed p[v].
func relabel(mask int, edges []graphEdge, p []int) int {
	index := make(map[graphEdge]int, len(edges))
	for i, e := range edges {
		index[e] = i
	}
	out := 0
	for i, e := range edges {
		if mask&(1<<i) != 0 {
			out |= 1 << index[graphEdge{p[e.from], p[e.to]}]
		}
	}
	return out
}

// canonicalGraph reports whether mask is the smallest mask among all
// relabelings of its graph: the one representative of its isomorphism class.
func canonicalGraph(mask int, edges []graphEdge, perms [][]int) bool {
	for _, p := range perms {
		if relabel(mask, edges, p) < mask {
			return false
		}
	}
	return true
}

// The race-mode sweep covers every graph: each of the 4096 masks is a
// relabeling of exactly one canonical mask, and there are 218 of them, the
// number of directed graphs on four unlabeled nodes (OEIS A000273).
func TestDecisionGraphClasses_CoverAll4096Graphs(t *testing.T) {
	edges := graphEdges(4)
	perms := permutations(4)
	require.Len(t, perms, 24)
	canonical := 0
	for mask := 0; mask < 1<<len(edges); mask++ {
		if canonicalGraph(mask, edges, perms) {
			canonical++
		}
		reps := map[int]bool{}
		for _, p := range perms {
			if m := relabel(mask, edges, p); canonicalGraph(m, edges, perms) {
				reps[m] = true
			}
		}
		require.Len(t, reps, 1, "graph %012b has exactly one canonical relabeling", mask)
	}
	assert.Equal(t, 218, canonical)
}
