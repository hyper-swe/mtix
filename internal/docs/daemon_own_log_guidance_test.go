// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package docs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// MTIX-259.2 (Commandment 15): the guidance an agent receives must let it
// configure, verify and recover the daemon's own size-capped log.
func TestDaemonOwnLog_GuidanceCoversConfigureVerifyRecover(t *testing.T) {
	bodies := map[string]string{"rendered sync skill": renderedSyncSkill(t)}
	for _, name := range []string{"USERMANUAL.md", ".claude-plugin/skills/mtix-sync.md", ".codex-plugin/skills/sync/SKILL.md"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", name))
		require.NoError(t, err)
		bodies[name] = string(raw)
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			for _, phrase := range []string{
				".mtix/logs/daemon.log", "daemon.log.max_size", "daemon.log.keep", "10MiB",
				"max_size x (keep+1)", "mtix config set daemon.log.max_size 5MiB", "mtix config set daemon.log.keep 3",
				"mtix daemon stop", "mtix daemon start", "daemon.log.rotation", "daemon.log.rotation.json",
				"mtix doctor --json", "never follows a symlink",
				"always includes the `daemon.log.rotation` row", "no daemon own log has been written yet",
				"writes its log lines to\nstderr", "mtix sync daemon", "holds the daemon lock rotates",
			} {
				require.Contains(t, body, phrase)
			}
		})
	}
}

func TestDaemonOwnLog_ConfigKeysAreDocumented(t *testing.T) {
	for _, name := range []string{
		"internal/docs/templates/skills/admin.md.tmpl", ".claude-plugin/skills/mtix-admin.md", ".codex-plugin/skills/admin/SKILL.md",
		"USERMANUAL.md", "docs/TROUBLESHOOTING.md",
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", name))
			require.NoError(t, err)
			require.Contains(t, string(raw), "`daemon.log.max_size`")
			require.Contains(t, string(raw), "`daemon.log.keep`")
		})
	}
}
