// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package oplocal

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHarnessMarkersUnset_ListsOnlyAbsentExactNames(t *testing.T) {
	all := HarnessMarkersUnset(nil)
	require.Contains(t, all, "CLAUDECODE")
	require.Contains(t, all, "PI_SESSION_ID")
	for _, name := range all {
		require.NotContains(t, name, "*", "wildcards are never listed")
	}

	some := HarnessMarkersUnset([]string{"CLAUDECODE=1", "PI_SESSION_ID=", "HOME=/x"})
	require.NotContains(t, some, "CLAUDECODE", "a set marker is not unset")
	require.Contains(t, some, "PI_SESSION_ID", "an empty value counts as unset")
	require.Len(t, some, len(all)-1)
}
