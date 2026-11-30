// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package docs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// rootRecreateStart and rootRecreateEnd bracket the passage of the sync skill
// and the user manual that settles a skipped ROOT task on a relay-only peer.
const (
	rootRecreateStart = "A skipped ROOT task creation on a peer with a relay and no hub"
	rootRecreateEnd   = "A deployment where no peer has a hub cannot create a root task at all"
)

// An agent that has only the generated docs must learn what a relay-only peer
// does with a skipped root (FR-21 §7, ADR-003 Addendum C rule 1): --recreate is
// refused there, the row is accepted here, the root is created again on a
// hub-connected peer, and the author peer, which still holds its original,
// closes the duplicate. The sync skill row, both plugin mirrors and the user
// manual quarantine section each say all of it (MTIX-289.1.1).
func TestRelayRootRecreateGuidance_SkillMirrorsAndManual_StateTheRelayOnlyRule(t *testing.T) {
	files := []string{
		"internal/docs/templates/skills/sync.md.tmpl",
		".claude-plugin/skills/mtix-sync.md",
		".codex-plugin/skills/sync/SKILL.md",
		"USERMANUAL.md",
	}
	required := []string{
		"relay and no hub",
		"`mtix sync quarantine resolve --recreate` is refused", // the refusal
		"--accept",           // accepting the row here
		"hub-connected peer", // where the root is created again
		"holds both copies",  // the author peer's duplicate
		`mtix cancel <id> --reason "duplicate of <other-id>"`, // and how to close it
	}
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join("..", "..", rel)) //nolint:gosec // fixed repo paths
		require.NoError(t, err, rel)
		text := strings.Join(strings.Fields(string(raw)), " ") // the manual wraps its lines
		start := strings.Index(text, rootRecreateStart)
		require.GreaterOrEqualf(t, start, 0, "%s must have the relay-only skipped-root passage", rel)
		end := strings.Index(text[start:], rootRecreateEnd)
		require.GreaterOrEqualf(t, end, 0, "%s: the passage must end with the no-hub sentence", rel)
		passage := text[start : start+end]
		for _, phrase := range required {
			require.Containsf(t, passage, phrase, "%s: the relay-only skipped-root passage must say %q", rel, phrase)
		}
	}
}
