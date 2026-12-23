// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// MTIX-219.69: "mtix decisions show" prints the address /decisions/<full id>
// when a server of this board answers on a loopback address; otherwise it
// prints none and says why. This file uses no symbol of the implementation, so
// on a tree without it these tests compile, run and fail.

func decisionAddress(port int, id string) string {
	return "http://127.0.0.1:" + strconv.Itoa(port) + "/decisions/" + id
}

// showJSONFields returns the top-level fields of "show --json".
func showJSONFields(t *testing.T, ref string) map[string]any {
	t.Helper()
	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", "show", ref, "--as", testFounder, "--json")), &got))
	return got
}

// publishForeignServe records this process as serving on a host that is not
// loopback (192.0.2.0/24 is reserved for documentation and is never routed).
func publishForeignServe(t *testing.T) {
	t.Helper()
	mtixDir, err := findMtixDir()
	require.NoError(t, err)
	require.NoError(t, publishServeRecord(mtixDir, os.Getpid(), "192.0.2.1", 6849, time.Unix(0, 0)))
	t.Cleanup(func() { _ = removeServeRecord(mtixDir, os.Getpid()) })
}

// The address holds the full id and nothing else, stands before the card, and
// the answer hint stays the last line.
func TestDecisionsShow_ServeOnLoopback_PrintsAddressBeforeTheCard(t *testing.T) {
	decisionsFixture(t)
	id, short := raiseOnTicket(t, "Merge the run?")
	port := startFakeServe(t, 6849)
	useDecisionEnv(t, false)

	out := mustDecisions(t, "", "show", short, "--as", testFounder)

	address := decisionAddress(port, id)
	require.Contains(t, out, address+"\n")
	assert.Less(t, strings.Index(out, address), strings.Index(out, "QUESTION"))
	assert.Equal(t, "Answer at a terminal: mtix decisions show "+short+" --as "+testFounder, lastLine(out))
}

func TestDecisionsShow_ServeOnLoopbackJSON_EmitsURLAndNoHint(t *testing.T) {
	decisionsFixture(t)
	id, short := raiseOnTicket(t, "Merge the run?")
	port := startFakeServe(t, 6849)

	got := showJSONFields(t, short)

	assert.Equal(t, decisionAddress(port, id), got["url"])
	assert.NotContains(t, got, "url_hint")
}

// The path does not change when the decision is answered.
func TestDecisionsShow_Answered_KeepsTheAddress(t *testing.T) {
	decisionsFixture(t)
	id, short := raiseOnTicket(t, "Merge the run?")
	useDecisionEnv(t, true)
	mustDecisions(t, "y\n", "answer", short, "--as", testFounder, "--option", "approve")
	port := startFakeServe(t, 6849)
	useDecisionEnv(t, false)

	out := mustDecisions(t, "", "show", short, "--as", testFounder)

	assert.Contains(t, out, decisionAddress(port, id)+"\n")
	assert.Equal(t, "This decision is ANSWERED.", lastLine(out))
}

func TestDecisionsShow_NoServe_PrintsNoAddressAndSaysHowToStart(t *testing.T) {
	decisionsFixture(t)
	_, short := raiseOnTicket(t, "Merge the run?")
	useDecisionEnv(t, false)

	out := mustDecisions(t, "", "show", short, "--as", testFounder)
	got := showJSONFields(t, short)

	assert.NotContains(t, out, "/decisions/")
	assert.Contains(t, out, "mtix serve")
	assert.NotContains(t, got, "url")
	assert.Contains(t, got["url_hint"], "mtix serve")
}

// The serve record is a file in the board folder, so a host from it that is not
// loopback is never printed.
func TestDecisionsShow_ServeRecordForeignHost_PrintsNoAddressAndSaysWhy(t *testing.T) {
	decisionsFixture(t)
	_, short := raiseOnTicket(t, "Merge the run?")
	publishForeignServe(t)
	useDecisionEnv(t, false)

	out := mustDecisions(t, "", "show", short, "--as", testFounder)
	got := showJSONFields(t, short)

	assert.NotContains(t, out, "192.0.2.1")
	assert.NotContains(t, out, "/decisions/")
	assert.Contains(t, out, "loopback")
	assert.NotContains(t, got, "url")
	assert.Contains(t, got["url_hint"], "loopback")
}
