// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestBulkClosed_RequiresTTYAndCompleteConfirmation_UsesLocalCutoff(t *testing.T) {
	decisionsFixture(t)
	var survivor string
	for _, ts := range []string{"2025-01-01T00:00:00Z", "2025-02-01T00:00:00Z"} {
		id, _ := raiseOnTicket(t, "Ship?")
		survivor = id
		mustDecisions(t, "", "withdraw", id, "--as", testAsker, "--reason-code", "no_longer_needed")
		_, err := app.store.WriteDB().ExecContext(t.Context(), `UPDATE decision_first_seen SET seen_at=? WHERE event_id IN (SELECT event_id FROM decision_events WHERE decision_id=? AND kind='withdraw')`, ts, id)
		require.NoError(t, err)
	}
	_, err := app.store.WriteDB().ExecContext(t.Context(), `UPDATE decision_local_meta SET baseline_at='2024-01-01T00:00:00Z' WHERE id=1`)
	require.NoError(t, err)
	count := func() string { return mustDecisions(t, "", "list", "--closed-unacked", "--as", testFounder, "--count") }
	args := []string{"ack-closed", "--as", testFounder, "--before", "2025-02-01T00:00:00Z"}
	require.Equal(t, "2\n", count())
	useDecisionEnv(t, false)
	_, _, err = runDecisions(t, "y\n", args...)
	require.Error(t, err)
	require.Equal(t, "2\n", count())
	useDecisionEnv(t, true)
	for _, in := range []string{"n\n", "y", ""} {
		_, _, _ = runDecisions(t, in, args...)
		require.Equal(t, "2\n", count())
	}
	mustDecisions(t, "y\n", args...)
	require.Equal(t, "1\n", count())
	require.Contains(t, mustDecisions(t, "", "list", "--closed-unacked", "--as", testFounder, "--json"), survivor)
}
