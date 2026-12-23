// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

// TestDecisionsLegacyConfig_TypedReads pins the typed getters: the value set,
// and the default for an unset or hand-edited unreadable value.
func TestDecisionsLegacyConfig_TypedReads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	cs, err := service.NewConfigService(path)
	require.NoError(t, err)
	assert.Equal(t, 14*24*time.Hour, cs.DecisionsLegacyWindow())
	assert.True(t, cs.DecisionsShowLegacy())

	_, err = cs.Set("decisions.legacy_window", "3d")
	require.NoError(t, err)
	_, err = cs.Set("decisions.show_legacy", "false")
	require.NoError(t, err)
	assert.Equal(t, 72*time.Hour, cs.DecisionsLegacyWindow())
	assert.False(t, cs.DecisionsShowLegacy())
	_, err = cs.Set("decisions.legacy_window", "36h")
	require.NoError(t, err)
	assert.Equal(t, 36*time.Hour, cs.DecisionsLegacyWindow())

	hand := "decisions:\n  legacy_window: fortnight\n  show_legacy: maybe\n"
	require.NoError(t, os.WriteFile(path, []byte(hand), 0o600))
	edited, err := service.NewConfigService(path)
	require.NoError(t, err)
	assert.Equal(t, 14*24*time.Hour, edited.DecisionsLegacyWindow(), "an unreadable window is the default")
	assert.True(t, edited.DecisionsShowLegacy(), "an unreadable show_legacy is the default")
}
