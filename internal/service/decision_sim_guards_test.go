// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"math/rand"
	"testing"

	"github.com/stretchr/testify/require"
)

func checkSimRaces(t *testing.T, r *simReplica, ids []string) {
	t.Helper()
	show := func(i int) DecisionView {
		v, err := r.svc.Show(t.Context(), ids[i], "")
		require.NoError(t, err)
		return v
	}
	a, b, c, d := show(0), show(1), show(2), show(5)
	require.Len(t, a.Answers, 2)
	require.ElementsMatch(t, []string{"agent-b", "agent-c"}, []string{a.Answers[0].Author, a.Answers[1].Author})
	require.Equal(t, DecisionWithdrawn, b.Card.State)
	require.Len(t, b.Answers, 1)
	require.Equal(t, DecisionSuperseded, c.Card.State)
	require.Equal(t, []string{a.ID}, c.Request.Supersedes)
	require.Equal(t, DecisionOpen, d.Card.State)
	require.Equal(t, []string{c.ID}, d.Request.Supersedes)
	// These independent requests have different targets. Check the collision
	// on the combined fold rather than expecting Show to load unrelated cards.
	left, right := show(3), show(4)
	both := FoldDecisions(append(left.Events, right.Events...), nil)
	require.True(t, both[left.ID].DuplicateKeyConflict)
	require.True(t, both[right.ID].DuplicateKeyConflict)
}

func TestDecisionSim_IndexFault(t *testing.T) {
	reps, ids, all := simWorld(t, rand.New(rand.NewSource(3)))
	r, id := reps[1], ids[2]
	ev := all[id]
	require.NotNil(t, ev)
	db := r.st.WriteDB()
	ctx := t.Context()
	check := func(want int) {
		for _, query := range []string{
			"SELECT count(*) FROM sync_events WHERE event_id=?",
			"SELECT count(*) FROM decision_events WHERE event_id=?",
			"SELECT count(*) FROM decision_index WHERE decision_id=?",
			`SELECT count(*) FROM nodes n,json_each(n.annotations) a WHERE json_extract(a.value,'$.id')=?`,
		} {
			var n int
			require.NoError(t, db.QueryRowContext(ctx, query, id).Scan(&n))
			require.Equal(t, want, n, query)
		}
	}
	check(0)
	_, err := db.ExecContext(ctx, `CREATE TRIGGER fail_projection BEFORE INSERT ON decision_events
BEGIN SELECT RAISE(ABORT,'simulated projection interruption'); END`)
	require.NoError(t, err)
	require.ErrorContains(t, r.deliver(ev, false), "simulated projection interruption")
	check(0)
	_, err = db.ExecContext(ctx, "DROP TRIGGER fail_projection")
	require.NoError(t, err)
	require.NoError(t, r.deliver(ev, false))
	require.NoError(t, r.deliver(ev, false))
	check(1)
	require.NoError(t, r.st.ReindexDecisions(ctx))
	check(1)
}
