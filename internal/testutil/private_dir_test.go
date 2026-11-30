// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package testutil_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/testutil"
)

// TestPrivateTempDir_TwoCalls_ReturnDistinctDirectories pins isolation
// between directories handed out within one test (MTIX-254.1).
func TestPrivateTempDir_TwoCalls_ReturnDistinctDirectories(t *testing.T) {
	require.NotEqual(t, testutil.PrivateTempDir(t), testutil.PrivateTempDir(t))
}
