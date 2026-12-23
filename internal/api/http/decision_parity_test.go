// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestEffectiveSuperseders(t *testing.T) {
	const id = decTestID
	event := func(name, key, target string) service.DecisionFoldEvent {
		e := service.DecisionFoldEvent{ID: name, Author: "asker", To: "user"}
		e.Payload.Kind = "request"
		e.Payload.DecisionRequest = &model.DecisionRequest{Key: key, Question: "Proceed?"}
		if target != "" {
			e.Payload.Supersedes = []string{target}
		}
		return e
	}
	c := event(id, "k", "D")
	v := service.DecisionView{ID: id, Asker: "asker", To: "user", Request: c.Payload.DecisionRequest, Events: []service.DecisionFoldEvent{c, event("E", "k", id), event("other", "wrong", id)}}
	check := func() {
		v.Card = service.FoldDecisions(append(v.Events[:len(v.Events):len(v.Events)], event("D", "k", "E")), nil)[id]
	}
	check()
	require.Empty(t, shownCard(t, v)["superseded_by"])
	v.Events = append(v.Events, event("F", "k", id))
	check()
	require.Equal(t, []any{"F"}, shownCard(t, v)["superseded_by"])
}
