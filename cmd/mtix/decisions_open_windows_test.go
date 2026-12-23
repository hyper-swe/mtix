// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecisionsOpenWindows(t *testing.T) {
	for _, args := range [][]string{{"open"}, {"open", "--revoke"}} {
		out, _, err := runDecisions(t, "", args...)
		require.EqualError(t, err, "web answering is not available on Windows yet, use mtix decisions answer")
		require.True(t, out == "")
	}
}
