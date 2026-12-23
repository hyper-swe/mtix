// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestEffectiveClosureArrival(t *testing.T) {
	base := time.Unix(100, 0).UTC()
	c, d, e, f, g := foldRequest("C"), foldRequest("D"), foldRequest("E"), foldRequest("F"), foldRequest("G")
	c.Payload.Supersedes = []string{"D"}
	d.Payload.Supersedes = []string{"E"}
	e.Payload.Supersedes = []string{"C"}
	f.Payload.Supersedes = []string{"C"}
	g.Payload.Supersedes = []string{"C"}
	rec := DecisionRecord{ID: "C", Events: []DecisionFoldEvent{c, e}, Scope: []DecisionFoldEvent{d}, BaselineAt: &base, FirstSeen: map[string]time.Time{"E": base, "F": base.Add(time.Hour), "G": base}}
	check := func(state DecisionState, flag bool, ids ...string) {
		t.Helper()
		req, card := foldRecord(rec)
		l := loaded{req: req, rec: rec, card: card}
		require.Equal(t, state, card.State)
		require.Equal(t, flag, l.closedWithoutYou("user-a"))
		v := DecisionView{ID: rec.ID, Asker: req.Author, Card: card, Events: rec.Events}
		require.Equal(t, ids, v.Closing().SupersededBy)
	}
	check(DecisionOpen, false)
	rec.Events = append(rec.Events, f)
	check(DecisionSuperseded, true, "F")
	rec.Events = append(rec.Events, g)
	check(DecisionSuperseded, false, "F", "G")
}
