// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package docs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A relay-attached store mints provisional child ids, never settles
// relay-carried tasks and refuses root creates without a hub (FR-21 §7, ADR-003
// Addendum C rule 1). An agent that only has the generated docs must learn it.
func TestRelayProvisionalGuidance_TemplatesAndManual_StateRule(t *testing.T) {
	files := []string{
		"USERMANUAL.md",
		"CHANGELOG.md",
		".claude-plugin/skills/mtix-sync.md",
		".codex-plugin/skills/sync/SKILL.md",
		"internal/docs/templates/skills/sync.md.tmpl",
		"internal/docs/templates/agents.md.tmpl",
		"internal/docs/templates/claude.md.tmpl",
	}
	required := []string{"provisional", "root tasks need a hub", "relay provisional mode", "never settled or renumbered"}
	for _, rel := range files {
		body, err := os.ReadFile(filepath.Join("..", "..", rel)) //nolint:gosec // fixed repo paths
		require.NoError(t, err, rel)
		for _, phrase := range required {
			require.Containsf(t, string(body), phrase, "%s must state %q", rel, phrase)
		}
	}
}
