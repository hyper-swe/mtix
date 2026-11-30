// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package transport

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

func TestRefuseDSNInTrackedConfig_EntryResolvingOutsideDir_RefusedUnread(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	mtixDir := filepath.Join(root, ".mtix")
	outside := filepath.Join(root, "outside.yaml")
	require.NoError(t, os.MkdirAll(mtixDir, 0o755))
	require.NoError(t, os.WriteFile(outside, []byte("sync.dsn: x\n"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(mtixDir, "config.yaml")))

	err = refuseDSNInTrackedConfig(mtixDir)

	require.ErrorIs(t, err, model.ErrInvalidInput)
	require.NotErrorIs(t, err, ErrDSNInTrackedFile, "the outside file is not read")
}

func TestRefuseDSNInTrackedConfig_EntryInsideDir_StillScanned(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	mtixDir := filepath.Join(root, ".mtix")
	require.NoError(t, os.MkdirAll(mtixDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(mtixDir, "real.yaml"), []byte("sync.dsn: x\n"), 0o600))
	require.NoError(t, os.Symlink("real.yaml", filepath.Join(mtixDir, "config.yaml")))

	require.ErrorIs(t, refuseDSNInTrackedConfig(mtixDir), ErrDSNInTrackedFile)
}
