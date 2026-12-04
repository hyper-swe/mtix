// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-340: inbox listings, JSON reads and acks name the project they ran
// against, so a seq read in one project is not acked in another by accident.
package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInboxListing_NamesProjectOnce(t *testing.T) {
	identityOperatorState(t)
	boardA := newInboxBoard(t, 3)
	boardB := newInboxBoard(t, 0)
	for _, tc := range []struct {
		format string
		want   string
	}{
		{"plain", "project: '" + boardA + "'\n"},
		{"context", "project: '" + boardA + "'\n"},
		{"prompt", "project: '" + boardA + "'\n"},
	} {
		t.Run(tc.format, func(t *testing.T) {
			out, err := runMtixIn(t, boardB, "-C", boardA, "inbox", "--agent", boardSelectionAgent, "--format", tc.format)
			require.NoError(t, err)
			assert.Contains(t, out, tc.want)
			assert.Equal(t, 1, strings.Count(out, "project: "), "named once per listing:\n%s", out)
			assert.NotContains(t, out, boardB, "the listing never names the project it did not read")
		})
	}
}

func TestInboxListing_ProjectPathNeedingQuotes_PlainMatchesContext(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a single quote is not valid in Windows path names")
	}
	identityOperatorState(t)
	for _, tc := range []struct{ name, leaf string }{
		{"space", "my project"},
		{"single quote", "it's"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), tc.leaf)
			board := newInboxBoardAt(t, root, 2)
			// One POSIX single-quoted word: an embedded quote becomes '\''.
			wantLine := "project: '" + strings.ReplaceAll(root, "'", `'\''`) + "'\n"
			for _, format := range []string{"plain", "context"} {
				out, err := runMtixIn(t, board, "inbox", "--agent", boardSelectionAgent, "--format", format)
				require.NoError(t, err)
				assert.Contains(t, out, wantLine, "format %s", format)
			}
		})
	}
}

func TestInboxJSONRead_ElementsCarryProject(t *testing.T) {
	identityOperatorState(t)
	boardA := newInboxBoard(t, 3)
	boardB := newInboxBoard(t, 0)
	out, err := runMtixIn(t, boardB, "-C", boardA, "--json", "inbox", "--agent", boardSelectionAgent)
	require.NoError(t, err)
	var events []map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &events), out)
	require.Len(t, events, 3)
	for _, e := range events {
		assert.Equal(t, boardA, e["project"])
		for _, key := range []string{"seq", "event_id", "node_id", "author", "body", "created_at"} {
			assert.Contains(t, e, key, "existing JSON fields stay")
		}
	}
}

func TestInboxJSONRead_Empty_StaysEmptyArray(t *testing.T) {
	identityOperatorState(t)
	board := newInboxBoard(t, 0)
	out, err := runMtixIn(t, board, "--json", "inbox", "--agent", boardSelectionAgent)
	require.NoError(t, err)
	assert.Equal(t, "[]", strings.TrimSpace(out), "an empty read has no element to carry a project")
}

func TestInboxJSONAck_CarriesProject(t *testing.T) {
	identityOperatorState(t)
	for _, through := range []bool{false, true} {
		t.Run(fmt.Sprintf("through=%v", through), func(t *testing.T) {
			board := newInboxBoard(t, 2)
			events := boardInbox(t, board)
			require.Len(t, events, 2)
			args := []string{"--json", "inbox", "ack", fmt.Sprint(events[1].Seq), "--agent", boardSelectionAgent}
			if through {
				args = append(args, "--through")
			}
			out, err := runMtixIn(t, board, args...)
			require.NoError(t, err)
			var got map[string]any
			require.NoError(t, json.Unmarshal([]byte(out), &got), out)
			assert.Equal(t, board, got["project"])
			assert.Equal(t, boardSelectionAgent, got["agent"])
		})
	}
}

func TestInboxAck_HostileProjectPath_PrintsSanitized(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("control characters are not valid in Windows path names")
	}
	identityOperatorState(t)
	boardA := newInboxBoard(t, 4)
	hostile := newInboxBoardAt(t, filepath.Join(t.TempDir(), "evil\x1b[31mred\xe2\x80\xaeend"), 0)
	events := boardInbox(t, boardA)
	require.NotEmpty(t, events)
	_, err := runMtixIn(t, hostile, "inbox", "ack", fmt.Sprint(events[len(events)-1].Seq), "--agent", boardSelectionAgent)
	require.Error(t, err)
	msg := err.Error()
	assert.Contains(t, msg, "project checked: ")
	assert.Contains(t, msg, "evil[31mredend", "the path stays readable")
	assert.NotContains(t, msg, "\x1b", "no terminal escape reaches the error text")
	assert.NotContains(t, msg, "\xe2\x80\xae", "no bidirectional override reaches the error text")
}
