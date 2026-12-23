// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package model

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The page and the terminal split a context by one rule (MTIX-219.71), so both
// read the same cases.
func TestSplitDecisionContext_SharedCases(t *testing.T) {
	raw, err := os.ReadFile("../../web/src/decisions/__tests__/context-split.json")
	require.NoError(t, err)
	var cases []struct{ Name, Context, Short, Full string }
	require.NoError(t, json.Unmarshal(raw, &cases))
	require.NotEmpty(t, cases)
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			short, full := SplitDecisionContext(tc.Context)
			require.Equal(t, tc.Short, short, "short text")
			require.Equal(t, tc.Full, full, "full background")
		})
	}
}

// The split is only for the eye: a long context travels as it was written, in
// the wire form protocol 1 has always had. The two digests were computed apart
// from this code, over the fixture request with this context added.
func TestDecisionContext_LongBackground_KeepsTheWireForm(t *testing.T) {
	context := "Short.\n\n# Tried\n\n" + strings.Repeat("A line with ü and \"quotes\".\n", 900)
	var wire map[string]any
	require.NoError(t, json.Unmarshal(decisionFixture(t, "request"), &wire))
	wire["context"] = context
	raw, err := json.Marshal(wire)
	require.NoError(t, err)
	long, err := DecodeDecision(raw, "asker", false)
	require.NoError(t, err)
	require.Equal(t, "f320a27e0ea6d647884ff21ca5eb6ce7f30709220a01b07a457fb371509555a0", long.PayloadSHA256)
	require.Equal(t, "fbc4c9ec4f9a83777a0727b0e4b65256fb35a8d5c87931fd679ed9deee311e09", long.IdentitySHA256)
	require.Equal(t, context, long.Payload.Context)

	plain, err := DecodeDecision(decisionFixture(t, "request"), "asker", false)
	require.NoError(t, err)
	long.Payload.Context = plain.Payload.Context
	require.Equal(t, plain.Payload, long.Payload, "nothing else of the request is read differently")
}
