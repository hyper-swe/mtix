// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

const closedNotice = "1 closed without your answer (mtix decisions list --closed-unacked)"

// MTIX-219.69: the default list counts the closures of every decision the
// viewer may answer, not only of those addressed to the viewer. A filter the
// caller gives still applies to the count.
func TestDecisionsList_ClosedNotice_CountsAListedAnswerer(t *testing.T) {
	decisionsFixture(t)
	closed, _ := raiseOnTicket(t, "Closed?", "--key", "alpha", "--answerer", "delegate")
	mustDecisions(t, "", "withdraw", closed, "--as", testAsker, "--reason-code", "no_longer_needed")
	raiseOnTicket(t, "Still open?", "--answerer", "delegate")
	_, err := app.store.WriteDB().ExecContext(t.Context(), `UPDATE decision_local_meta SET baseline_at='2000-01-01T00:00:00Z' WHERE id=1`)
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		viewer       string
		filter       []string
		closed, open int
		items        int
	}{
		"delegate":             {viewer: "delegate", closed: 1},
		"addressee":            {viewer: testFounder, closed: 1, open: 1, items: 1},
		"stranger":             {viewer: "stranger"},
		"delegate, all":        {viewer: "delegate", filter: []string{"--all"}, closed: 1, open: 1, items: 1},
		"delegate, to founder": {viewer: "delegate", filter: []string{"--to", testFounder}, closed: 1, open: 1, items: 1},
		"delegate, to another": {viewer: "delegate", filter: []string{"--to", "someone-else"}},
		"delegate, its key":    {viewer: "delegate", filter: []string{"--key", "alpha"}, closed: 1},
		"delegate, other key":  {viewer: "delegate", filter: []string{"--key", "beta"}},
	} {
		t.Run(name, func(t *testing.T) {
			args := append([]string{"list", "--as", tc.viewer}, tc.filter...)

			var page decisionListJSON
			require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", append(args, "--json")...)), &page))
			assert.Equal(t, tc.closed, page.ClosedUnacked, "closed_unacked")
			assert.Equal(t, tc.open, page.Open, "open")
			assert.Len(t, page.Items, tc.items)

			useDecisionEnv(t, false)
			out := mustDecisions(t, "", args...)
			if tc.closed == 0 {
				assert.NotContains(t, out, "closed without your answer")
				return
			}
			assert.Contains(t, out, closedNotice)
		})
	}
}

// countingDecisionStore counts the list reads of the service.
type countingDecisionStore struct {
	service.DecisionStore
	reads int
}

func (s *countingDecisionStore) ListDecisionIDs(ctx context.Context, f service.DecisionFilter) ([]string, error) {
	s.reads++
	return s.DecisionStore.ListDecisionIDs(ctx, f)
}

// MTIX-219.69: only the default list reads a second time for the closure
// count, and it follows every page of that read.
func TestDecisionsList_ClosedNotice_ReadsOnlyWhatItShows(t *testing.T) {
	decisionsFixture(t)
	for _, question := range []string{"First closed?", "Second closed?"} {
		closed, _ := raiseOnTicket(t, question, "--answerer", "delegate")
		mustDecisions(t, "", "withdraw", closed, "--as", testAsker, "--reason-code", "no_longer_needed")
	}
	_, err := app.store.WriteDB().ExecContext(t.Context(), `UPDATE decision_local_meta SET baseline_at='2000-01-01T00:00:00Z' WHERE id=1`)
	require.NoError(t, err)
	useDecisionEnv(t, false)

	for name, tc := range map[string]struct {
		opts  decisionListOpts
		reads int
		want  string
	}{
		// One card to a page: one read for the list, two for the closures.
		"default, later page": {reads: 3, want: "2 closed without your answer"},
		"count":               {opts: decisionListOpts{count: true}, reads: 1, want: "0"},
		"history":             {opts: decisionListOpts{history: true}, reads: 1},
	} {
		t.Run(name, func(t *testing.T) {
			store := &countingDecisionStore{DecisionStore: service.NewSQLiteDecisionStore(app.store)}
			svc, err := service.NewDecisionService(store, service.DecisionConfig{Now: app.decisionEnv.now})
			require.NoError(t, err)
			cmd := &cobra.Command{}
			var out bytes.Buffer
			cmd.SetOut(&out)
			r := decisionRun{cmd: cmd, svc: svc, env: *app.decisionEnv, who: "delegate", pageSize: 1}

			require.NoError(t, r.list(t.Context(), tc.opts))

			assert.Equal(t, tc.reads, store.reads)
			assert.Contains(t, out.String(), tc.want)
		})
	}
}
