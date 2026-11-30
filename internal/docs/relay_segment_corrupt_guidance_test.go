// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// The RELAY_SEGMENT_CORRUPT guidance offers only test-proven recoveries (MTIX-265.1).
package docs

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRelaySegmentCorrupt_SkillRow_OffersOnlyTestProvenRecoveries(t *testing.T) {
	for _, path := range []string{
		"templates/skills/sync.md.tmpl",
		"../../.claude-plugin/skills/mtix-sync.md",
		"../../.codex-plugin/skills/sync/SKILL.md",
	} {
		t.Run(path, func(t *testing.T) {
			body, err := os.ReadFile(path)
			require.NoError(t, err)
			var rows []string
			for _, line := range strings.Split(string(body), "\n") {
				if strings.HasPrefix(line, "| `RELAY_SEGMENT_CORRUPT` |") {
					rows = append(rows, line)
				}
			}
			require.Len(t, rows, 1)
			row := rows[0]
			require.Contains(t, row, "Restore the original segment file")
			require.Contains(t, row, "`mtix sync relay republish` and `reset-peer` do NOT clear it")
			require.Contains(t, row, "A new project cloned from a snapshot does not clear it either")
			requireNoUnprovenRecovery(t, row)
		})
	}
}

func TestRelaySegmentCorrupt_TroubleshootingSentence_OffersOnlyTestProvenRecoveries(t *testing.T) {
	const sentence = "Restore the original segment file from a backup of the relay medium (the next poll resumes by itself); " +
		"in this build nothing else recovers a damaged segment that stays on the medium, so if no backup exists tell the user. " +
		"`mtix sync relay republish` and `reset-peer` do not clear a damaged middle segment (they write after it and the reader stops at it first), " +
		"and a new project cloned from a snapshot stops at it again."
	for _, path := range []string{"templates/troubleshooting.md.tmpl", "../../docs/TROUBLESHOOTING.md"} {
		t.Run(path, func(t *testing.T) {
			body, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, 1, strings.Count(string(body), sentence))
			requireNoUnprovenRecovery(t, sentence)
		})
	}
}

// requireNoUnprovenRecovery refuses, in any casing or wording, a republish or
// reset-peer cure and a re-bootstrap cure: republish and reset-peer each appear
// exactly once, inside the sentence that says they do not clear the segment.
func requireNoUnprovenRecovery(t *testing.T, text string) {
	t.Helper()
	low := strings.ToLower(text)
	require.Equal(t, 1, strings.Count(low, "republish"))
	require.Equal(t, 1, strings.Count(low, "reset-peer"))
	require.Zero(t, strings.Count(low, "reset peer"))
	for _, offered := range []string{"re-bootstrap", "rebootstrap", "rejoin", "ask that peer", "--from"} {
		require.NotContains(t, low, offered)
	}
}
