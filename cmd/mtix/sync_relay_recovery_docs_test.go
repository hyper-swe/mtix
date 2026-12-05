// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// Pins the relay-record fix text that doctor prints to the sync skill that
// tells agents about it (FR-21 5.6, MTIX-291.1; Commandment 15).
package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRelayRecoveryStrings_MatchDocs(t *testing.T) {
	root := filepath.Join("..", "..")
	docs := []string{
		"internal/docs/templates/skills/sync.md.tmpl",
		".claude-plugin/skills/mtix-sync.md",
		".codex-plugin/skills/sync/SKILL.md",
	}
	fixes := map[string]string{
		"fallback":   relayMetaFallbackRecovery,
		"legacy":     relayMetaLegacyRecovery,
		"reinit":     relayMetaReinitRecovery,
		"moved":      relayMetaMovedRecovery,
		"wrong copy": relayMetaWrongCopyRecovery,
		"verify":     relayMetaVerifyFailedRecovery,
	}
	for _, doc := range docs {
		raw, err := os.ReadFile(filepath.Join(root, doc)) //nolint:gosec // test reads repository files
		require.NoError(t, err)
		for name, fix := range fixes {
			require.Contains(t, string(raw), fix, "%s must carry the %s text verbatim", doc, name)
		}
	}
}
