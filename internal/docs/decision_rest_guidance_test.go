// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package docs

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDecisionRESTGuidance_SaysWhatASessionMayChange keeps the agent
// instructions and the security model in step with the served routes: a
// person's browser session may answer, and agents change nothing over REST
// (MTIX-219.19).
func TestDecisionRESTGuidance_SaysWhatASessionMayChange(t *testing.T) {
	agents := []string{
		"Do not change a decision over REST.",
		"Raise, outcome and withdraw answer `503 DECISIONS_UNAVAILABLE`.",
		"`401 SESSION_REQUIRED` for a local request with `X-Requested-With: mtix`",
		"`403` for one without that header, with another origin or none",
		"do not open or use such a session",
	}
	security := []string{
		"**Changes need a session.**",
		"`401 SESSION_REQUIRED`",
		"`403 ORIGIN_MISMATCH` to one with another origin or none",
		"refused first, with `403 NOT_LOOPBACK`",
		"Raise, outcome and withdraw answer `503 DECISIONS_UNAVAILABLE`",
	}
	for path, want := range map[string][]string{
		"templates/agents.md.tmpl":     agents,
		"../../docs/AGENTS.md":         agents,
		"../../docs/codex/AGENTS.md":   agents,
		"../../docs/SECURITY-MODEL.md": security,
	} {
		t.Run(path, func(t *testing.T) {
			body, err := os.ReadFile(path)
			require.NoError(t, err)
			for _, phrase := range want {
				assert.Contains(t, string(body), phrase)
			}
			assert.NotContains(t, string(body), "refuses every change")
			assert.NotContains(t, string(body), "do not try to raise, answer or withdraw")
			assert.NotContains(t, string(body), "**Changes are off.**")
		})
	}
}
