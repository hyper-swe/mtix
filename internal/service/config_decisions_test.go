// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service_test

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// MTIX-219.15: decisions.* keys validate, persist, and are listed.
func TestConfig_DecisionsKeys_Defaults(t *testing.T) {
	cs, err := service.NewConfigService("")
	require.NoError(t, err)
	want := map[string]string{
		"decisions.answer_as": "", "decisions.awaiting_outcome_days": "3",
		"decisions.max_refusals": "", "decisions.raise_per_hour": "",
		"decisions.legacy_window": "14", "decisions.show_legacy": "true",
	}
	for k, v := range want {
		got, err := cs.Get(k)
		require.NoError(t, err, k)
		assert.Equal(t, v, got, k)
	}
	got, err := cs.Get("decisions.require_link.gate-2")
	require.NoError(t, err)
	assert.Equal(t, "", got)
}

var (
	category64 = "decisions.require_link." + strings.Repeat("c", 64)
	category65 = "decisions.require_link." + strings.Repeat("c", 65)
)

func TestConfig_DecisionsKeys_SetValidates(t *testing.T) {
	tests := []struct {
		key, val string
		wantErr  bool
	}{
		// Exact bounds (r2): each row kills one boundary mutant.
		{"decisions.awaiting_outcome_days", "1", false},
		{"decisions.legacy_window", "3650", false},
		{"decisions.legacy_window", "3651", true},
		{"decisions.max_refusals", "1000000", false},
		{"decisions.max_refusals", "1000001", true},
		{"decisions.require_link.Gate", "review", true},
		{category64, "review", false},
		{category65, "review", true},
		{"decisions.answer_as", "vimal", false},
		{"decisions.answer_as", "cli", true},
		{"decisions.answer_as", "Bad Id", true},
		{"decisions.awaiting_outcome_days", "7", false},
		{"decisions.awaiting_outcome_days", "0", true},
		{"decisions.awaiting_outcome_days", "x", true},
		{"decisions.awaiting_outcome_days", "", true},
		{"decisions.max_refusals", "3", false},
		{"decisions.max_refusals", "", false},
		{"decisions.max_refusals", "-1", true},
		{"decisions.raise_per_hour", "20", false},
		{"decisions.raise_per_hour", "99999999", true},
		{"decisions.legacy_window", "30", false},
		{"decisions.legacy_window", "0", true},
		{"decisions.show_legacy", "false", false},
		{"decisions.show_legacy", "maybe", true},
		{"decisions.require_link.gate-2", "review", false},
		{"decisions.require_link.gate-2", "", false},
		{"decisions.require_link.gate-2", "video", true},
		{"decisions.require_link.Bad Cat", "review", true},
		{"decisions.require_link.", "review", true},
	}
	// Malformed require_link keys are refused as keys, every other refusal as a value.
	badKeys := map[string]bool{
		"decisions.require_link.": true, "decisions.require_link.Bad Cat": true,
		"decisions.require_link.Gate": true, category65: true,
	}
	for _, tc := range tests {
		t.Run(tc.key+"="+tc.val, func(t *testing.T) {
			cs, err := service.NewConfigService(filepath.Join(t.TempDir(), "config.yaml"))
			require.NoError(t, err)
			_, err = cs.Set(tc.key, tc.val)
			if tc.wantErr {
				require.Error(t, err)
				if badKeys[tc.key] {
					assert.ErrorIs(t, err, model.ErrInvalidConfigKey)
				} else {
					assert.ErrorIs(t, err, model.ErrInvalidInput)
				}
				return
			}
			require.NoError(t, err)
		})
	}
}

// r3 (review S2): every numeric decisions.* key, both bounds. The maxima are
// literals, not the constants, so a changed bound or a key wired to the wrong
// constant fails here.
func TestConfig_DecisionsKeys_NumericBounds(t *testing.T) {
	for _, k := range []struct {
		key string
		max int
	}{
		{"decisions.awaiting_outcome_days", 3650},
		{"decisions.legacy_window", 3650},
		{"decisions.max_refusals", 1000000},
		{"decisions.raise_per_hour", 1000000},
	} {
		for val, ok := range map[string]bool{
			"0": false, "1": true, strconv.Itoa(k.max): true, strconv.Itoa(k.max + 1): false,
		} {
			t.Run(k.key+"="+val, func(t *testing.T) {
				cs, err := service.NewConfigService(filepath.Join(t.TempDir(), "config.yaml"))
				require.NoError(t, err)
				_, err = cs.Set(k.key, val)
				if ok {
					require.NoError(t, err)
					return
				}
				require.ErrorIs(t, err, model.ErrInvalidInput)
			})
		}
	}
}

// r2 (review S3): Set stores the canonical form, so readers never normalise.
func TestConfig_DecisionsKeys_StoresCanonicalValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	cs, err := service.NewConfigService(path)
	require.NoError(t, err)
	for k, v := range map[string]string{
		"decisions.legacy_window": " 7 ", "decisions.max_refusals": "007",
		"decisions.raise_per_hour": "+20", "decisions.show_legacy": " TRUE ",
	} {
		_, err = cs.Set(k, v)
		require.NoError(t, err, k)
	}
	reloaded, err := service.NewConfigService(path)
	require.NoError(t, err)
	for k, want := range map[string]string{
		"decisions.legacy_window": "7", "decisions.max_refusals": "7",
		"decisions.raise_per_hour": "20", "decisions.show_legacy": "true",
	} {
		got, err := reloaded.Get(k)
		require.NoError(t, err, k)
		assert.Equal(t, want, got, k)
	}
}

func TestConfig_DecisionsKeys_PersistAndDelete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	cs, err := service.NewConfigService(path)
	require.NoError(t, err)
	for k, v := range map[string]string{
		"decisions.answer_as": "vimal", "decisions.legacy_window": "30",
		"decisions.require_link.gate-2": "review", "decisions.show_legacy": "false",
	} {
		_, err = cs.Set(k, v)
		require.NoError(t, err, k)
	}

	reloaded, err := service.NewConfigService(path)
	require.NoError(t, err)
	got, _ := reloaded.Get("decisions.answer_as")
	assert.Equal(t, "vimal", got)
	got, _ = reloaded.Get("decisions.legacy_window")
	assert.Equal(t, "30", got)
	got, _ = reloaded.Get("decisions.show_legacy")
	assert.Equal(t, "false", got)
	assert.Equal(t, "review", reloaded.DecisionsRequireLink("gate-2"))
	assert.Equal(t, "", reloaded.DecisionsRequireLink("other"))

	require.NoError(t, reloaded.Delete("decisions.require_link.gate-2"))
	require.NoError(t, reloaded.Delete("decisions.legacy_window"))
	again, err := service.NewConfigService(path)
	require.NoError(t, err)
	assert.Equal(t, "", again.DecisionsRequireLink("gate-2"))
	got, _ = again.Get("decisions.legacy_window")
	assert.Equal(t, "14", got)
}

func TestConfig_DecisionsKeys_Listed(t *testing.T) {
	keys := service.ValidConfigKeys()
	for _, k := range []string{
		"decisions.answer_as", "decisions.awaiting_outcome_days", "decisions.max_refusals",
		"decisions.raise_per_hour", "decisions.legacy_window", "decisions.show_legacy",
		"decisions.require_link.<category>",
	} {
		assert.Contains(t, keys, k)
	}
}
