// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSyncDoctorHelp_NoFixedCheckCount(t *testing.T) {
	cmd := newSyncDoctorCmd()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetArgs([]string{"--help"})
	require.NoError(t, cmd.Execute())

	help := strings.Join(strings.Fields(output.String()), " ")
	require.Contains(t, help, "There is no fixed number of checks: the report depends on configuration")
	require.Contains(t, help, "Local and hub checks include:")
	require.Contains(t, help, "Relay checks: when sync.relay.dir is unset, relay configured passes.")
	// Reject numeric and spelled-out totals without forbidding exit codes or time budgets.
	const number = `[0-9]+|zero|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve|[a-z]+teen|twenty|thirty|forty|fifty|sixty|seventy|eighty|ninety|hundred|thousand`
	for _, tc := range []struct{ name, text string }{
		{"Short", cmd.Short},
		{"Long", cmd.Long},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := strings.Join(strings.Fields(tc.text), " ")
			require.NotRegexp(t, `(?i)\b(?:`+number+`)[ -](?:health |sync |local |hub |relay |diagnostic )*checks\b`, text)
		})
	}
}
