// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecisionSessionWindowsGuidance(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	_, err := NewDecisionSessions(t.TempDir())
	require.ErrorContains(t, err, "web answering is not available on Windows yet, use mtix decisions answer")
	files, err := os.ReadDir(home)
	require.NoError(t, err)
	require.Empty(t, files)
}
