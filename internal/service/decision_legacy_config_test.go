// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// TestDecisionsLegacyConfig_KeysDefaultsAndValidation pins the two ADR-008
// section 10 keys: decisions.legacy_window (14d) and decisions.show_legacy
// (true), and refuses a value that would be read as something else later.
func TestDecisionsLegacyConfig_KeysDefaultsAndValidation(t *testing.T) {
	cs, err := service.NewConfigService(filepath.Join(t.TempDir(), "config.yaml"))
	require.NoError(t, err)
	assert.Contains(t, service.ValidConfigKeys(), "decisions.legacy_window")
	assert.Contains(t, service.ValidConfigKeys(), "decisions.show_legacy")

	v, err := cs.Get("decisions.legacy_window")
	require.NoError(t, err)
	assert.Equal(t, "14d", v)
	v, err = cs.Get("decisions.show_legacy")
	require.NoError(t, err)
	assert.Equal(t, "true", v)

	for _, ok := range []string{"1d", "14d", "365d", "36h", "90m", "8760h"} {
		_, err := cs.Set("decisions.legacy_window", ok)
		require.NoError(t, err, ok)
	}
	for _, bad := range []string{"0d", "0s", "-1h", "-3d", "366d", "8761h", "d", "14 days", "1.5d", "fortnight", "99999999999999999999d"} {
		_, err := cs.Set("decisions.legacy_window", bad)
		require.ErrorIs(t, err, model.ErrInvalidInput, bad)
		assert.ErrorContains(t, err, "decisions.legacy_window", bad)
	}
	for _, ok := range []string{"true", "false", "1", "0", "TRUE"} {
		_, err := cs.Set("decisions.show_legacy", ok)
		require.NoError(t, err, ok)
	}
	for _, bad := range []string{"yes", "on", "", "maybe"} {
		_, err := cs.Set("decisions.show_legacy", bad)
		require.ErrorIs(t, err, model.ErrInvalidInput, bad)
		assert.ErrorContains(t, err, "decisions.show_legacy", bad)
	}
}
