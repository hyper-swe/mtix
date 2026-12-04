// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// requireOnlyEntries asserts dir holds exactly the named entries (no temp file).
func requireOnlyEntries(t *testing.T, dir string, names ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		got = append(got, e.Name())
	}
	require.ElementsMatch(t, names, got, "no temp file is left in the config directory")
}

// TestWriteFileAtomic_StepFails_ReportsStepAndRemovesTemp pins that a failed
// write, chmod, sync or close step is reported with its step name and cause,
// leaves the existing config unchanged and removes the temp file.
func TestWriteFileAtomic_StepFails_ReportsStepAndRemovesTemp(t *testing.T) {
	errInjected := errors.New("injected step failure")
	tests := []struct {
		step     string
		wantText string
	}{
		{"write temp config", "write temp config"},
		{"chmod temp config", "chmod temp config"},
		{"sync temp config", "sync temp config"},
		{"close temp config", "close temp config"},
	}
	for _, tt := range tests {
		t.Run(tt.step, func(t *testing.T) {
			cfg, mtixDir, _ := confinementFixture(t)
			require.NoError(t, os.WriteFile(cfg, []byte("old"), 0o600))
			hooks := &configHooks{stepErr: func(step string) error {
				if step == tt.step {
					return errInjected
				}
				return nil
			}}

			err := writeFileAtomicWithHooks(cfg, []byte("new"), hooks)

			require.ErrorIs(t, err, errInjected)
			require.ErrorContains(t, err, tt.wantText)
			got, readErr := os.ReadFile(cfg) //nolint:gosec // test path
			require.NoError(t, readErr)
			require.Equal(t, "old", string(got), "the existing config is unchanged")
			requireOnlyEntries(t, mtixDir, "config.yaml")
		})
	}
}

// TestWriteFileAtomic_ReplaceFails_ReportsAndRemovesTemp pins that a failed
// replace of the config entry is reported and removes the temp file.
func TestWriteFileAtomic_ReplaceFails_ReportsAndRemovesTemp(t *testing.T) {
	cfg, mtixDir, _ := confinementFixture(t)
	occupy := func() {
		require.NoError(t, os.Mkdir(cfg, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(cfg, "keep"), []byte("x"), 0o600))
	}

	err := writeFileAtomicWithHooks(cfg, []byte("new"), &configHooks{afterOpen: occupy})

	require.Error(t, err)
	require.ErrorContains(t, err, "replace config")
	requireOnlyEntries(t, mtixDir, "config.yaml")
}

// TestWriteFileAtomic_StepsSucceed_ReplacesWithoutTemp pins the success
// counterpart: with every step passing the new content is in place.
func TestWriteFileAtomic_StepsSucceed_ReplacesWithoutTemp(t *testing.T) {
	cfg, mtixDir, _ := confinementFixture(t)
	require.NoError(t, os.WriteFile(cfg, []byte("old"), 0o600))
	hooks := &configHooks{stepErr: func(string) error { return nil }}

	require.NoError(t, writeFileAtomicWithHooks(cfg, []byte("new"), hooks))

	got, err := os.ReadFile(cfg) //nolint:gosec // test path
	require.NoError(t, err)
	require.Equal(t, "new", string(got))
	requireOnlyEntries(t, mtixDir, "config.yaml")
}

// TestConfigIO_DirIdentityUnknown_Refused pins that a read and a write are
// refused when the directory has no recorded identity.
func TestConfigIO_DirIdentityUnknown_Refused(t *testing.T) {
	tests := []struct {
		name string
		run  func(cfg string, hooks *configHooks) error
	}{
		{"write", func(cfg string, hooks *configHooks) error {
			return writeFileAtomicWithHooks(cfg, []byte("prefix: NEW\n"), hooks)
		}},
		{"read", func(cfg string, hooks *configHooks) error {
			_, err := readFileConfined(cfg, hooks)
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			dir := filepath.Join(root, ".mtix")
			cfg := filepath.Join(dir, "config.yaml")
			create := func() { require.NoError(t, os.MkdirAll(dir, 0o755)) }

			err = tt.run(cfg, &configHooks{beforeOpen: create})

			require.ErrorIs(t, err, model.ErrInvalidInput)
			requireOnlyEntries(t, dir)
		})
	}
}
