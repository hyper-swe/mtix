// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

// MTIX-219.38 acceptance 3: the layout of the human card does not change the
// --json card. This file uses nothing of the layout, so the same test and
// golden also run on a tree without it.

// goldenDir is fixed before any test runs: decisionsFixture changes the
// working directory, so a relative path would not be found after it.
var goldenDir, errGoldenDir = filepath.Abs(filepath.Join("testdata", "decisions"))

// goldenCheck compares got with testdata/decisions/<name>.
func goldenCheck(t *testing.T, name, got string) {
	t.Helper()
	require.NoError(t, errGoldenDir)
	want, err := os.ReadFile(filepath.Join(goldenDir, name)) //nolint:gosec // G304: fixed test path.
	require.NoError(t, err)
	assert.Equal(t, string(want), got)
}

var cardTimes = regexp.MustCompile(`"(raised_at|at)": "[^"]+"`)

func TestDecisionsShow_JSONCard_MatchesTheGoldenBytes(t *testing.T) {
	decisionsFixture(t)
	var res decisionResultJSON
	require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", "raise", "TEST-1", "--as", testAsker, "--to", testFounder, "--json",
		"--question", "Merge the run?", "--context", "Line one.\n  Line two.", "--option", "approve=Merge it|Ships today",
		"--option", "wait!=Wait|One more day", "--input", "wait=text", "--recommend", "approve", "--reason", "Tests pass.",
		"--link-open", "review=https://example.org/review", "--deadline", "2099-01-01T00:00:00Z", "--key", "k1", "--category", "gate")), &res))
	svc, err := service.NewDecisionService(service.NewSQLiteDecisionStore(app.store), service.DecisionConfig{Now: app.decisionEnv.now})
	require.NoError(t, err)
	v, err := svc.Show(context.Background(), res.ID, "")
	require.NoError(t, err)
	require.Len(t, v.Events, 1)
	require.Equal(t, res.ID, v.Events[0].ID)
	when := service.DecisionEventTime(v.Events[0].ID)
	require.NotNil(t, when)
	stamp, err := json.Marshal(when)
	require.NoError(t, err)
	for _, tty := range []bool{true, false} {
		useDecisionEnv(t, tty)
		out := mustDecisions(t, "", "show", res.ShortID, "--as", testFounder, "--json")
		require.Equal(t, []string{`"raised_at": ` + string(stamp), `"at": ` + string(stamp)}, cardTimes.FindAllString(out, -1))
		out = strings.NewReplacer(res.ID, "<id>", res.ShortID, "<short id>").Replace(out)
		goldenCheck(t, "show.json.golden", cardTimes.ReplaceAllString(out, `"$1": "<time>"`))
	}
}
