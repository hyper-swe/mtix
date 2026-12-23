// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hyper-swe/mtix/internal/service"
	"github.com/stretchr/testify/require"
)

// MTIX-219.71: the background of a decision, given by the asker.

func backgroundFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "background.md")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	return path
}

func raiseWith(t *testing.T, extra ...string) (decisionResultJSON, string, error) {
	t.Helper()
	return raiseFree(t, append([]string{"--option", "a=A"}, extra...)...)
}

// raiseFree raises a decision without options, to be answered in own words.
func raiseFree(t *testing.T, extra ...string) (decisionResultJSON, string, error) {
	t.Helper()
	out, errOut, err := runDecisions(t, "", append([]string{"raise", "TEST-1", "--as", testAsker, "--to", testFounder,
		"--question", "Which?", "--json"}, extra...)...)
	var res decisionResultJSON
	if err == nil {
		require.NoError(t, json.Unmarshal([]byte(out), &res), "stdout is one JSON document: %q", out)
	}
	return res, errOut, err
}

func TestDecisionsRaise_ContextAndFile_AreJoinedInOrder(t *testing.T) {
	const bom = "\ufeff"
	for _, tc := range []struct{ name, text, file, want string }{
		{"text then file", "Short text.\n", "# Situation\n\nMore.\n", "Short text.\n\n# Situation\n\nMore.\n"},
		{"file alone", "", "Only the file.\n", "Only the file.\n"},
		{"blank text", " \n", "Only the file.\n", "Only the file.\n"},
		{"byte order mark", "", bom + "Clean.", "Clean."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decisionsFixture(t)
			res, _, err := raiseWith(t, "--context", tc.text, "--context-file", backgroundFile(t, tc.file))
			require.NoError(t, err)
			require.Equal(t, tc.want, showCard(t, res.ID).Context)
		})
	}
}

// journalTail is the number of events in the journal and the last of them.
func journalTail(t *testing.T) (tail struct{ events, last int64 }) {
	t.Helper()
	require.NoError(t, app.store.WriteDB().QueryRowContext(t.Context(),
		"SELECT COUNT(*), COALESCE(MAX(rowid),0) FROM sync_events").Scan(&tail.events, &tail.last))
	return tail
}

func TestDecisionsRaise_BackgroundLimit_RefusesBeforeAnyWrite(t *testing.T) {
	decisionsFixture(t)
	res, _, err := raiseWith(t, "--context-file", backgroundFile(t, strings.Repeat("b", 32768)))
	require.NoError(t, err)
	require.Len(t, showCard(t, res.ID).Context, 32768)

	invalid := backgroundFile(t, "bad \xff text")
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{"file", "background is larger than 32768 bytes", []string{"--context-file", backgroundFile(t, strings.Repeat("b", 32769))}},
		{"text and file", "background is larger than 32768 bytes", []string{"--context", "s", "--context-file", backgroundFile(t, strings.Repeat("b", 32766))}},
		{"text", "background is larger than 32768 bytes", []string{"--context", strings.Repeat("b", 32769)}},
		{"far over", "background is larger than 32768 bytes", []string{"--context-file", backgroundFile(t, strings.Repeat("b", 100000))}},
		{"not UTF-8", invalid, []string{"--context-file", invalid}},
		{"not a file", "is not a regular file", []string{"--context-file", t.TempDir()}},
		{"over 64 KiB once escaped", "is larger than 65536 bytes in all", []string{"--context-file", backgroundFile(t, strings.Repeat(`"`, 32768))}},
		{"no such file", "--context-file", []string{"--context-file", filepath.Join(t.TempDir(), "none.md")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := journalTail(t)
			_, _, raiseErr := raiseWith(t, tc.args...)
			require.ErrorContains(t, raiseErr, tc.want)
			require.Equal(t, before, journalTail(t), "no event was written")
			var listed decisionListJSON
			require.NoError(t, json.Unmarshal([]byte(mustDecisions(t, "", "list", "--as", testFounder, "--json")), &listed))
			require.Len(t, listed.Items, 1, "the person sees the one card")
		})
	}
	_, _, err = raiseWith(t, "--context", strings.Repeat("b", 32769))
	require.ErrorContains(t, err, "--link doc=<url>")
	require.Equal(t, service.DecisionInvalidInput, service.DecisionErrorCode(err))
}

// printedWithdraw is the withdraw command of the warning, as printed.
func printedWithdraw(t *testing.T, errOut string) string {
	t.Helper()
	_, rest, ok := strings.Cut(errOut, "When that has worked: ")
	require.True(t, ok, errOut)
	command, _, ok := strings.Cut(rest, " (first look")
	require.True(t, ok, errOut)
	return command
}

func TestBackgroundWarning_IdentityIsQuotedForTheShell(t *testing.T) {
	got := backgroundWarning(service.DecisionBackgroundGap{}, "0123456789abcdef", "o'neil x")
	require.Contains(t, got, `raise again with --as 'o'\''neil x' and --context-file <file>`)
	require.Contains(t, got, `--reason-code replaced --as 'o'\''neil x' (first look`)
}

// The path is the asker's own, but the terminal still gets no control characters.
func TestDecisionsRaise_UnreadableFile_PathIsPrintedSafely(t *testing.T) {
	decisionsFixture(t)
	_, _, err := raiseWith(t, "--context-file", filepath.Join(t.TempDir(), "no\x1b[31mne.md"))
	require.ErrorContains(t, err, "read --context-file: ")
	require.NotContains(t, err.Error(), "\x1b")
}

// The warning goes to stderr and into the JSON result, the exit code stays 0,
// and the way out it names works as written.
func TestDecisionsRaise_LittleBackground_WarnsAndTheWayOutWorks(t *testing.T) {
	full := backgroundFile(t, strings.Repeat("Enough background. ", 30))

	t.Run("without a key: raise, then withdraw", func(t *testing.T) {
		decisionsFixture(t)
		res, errOut, err := raiseWith(t)
		require.NoError(t, err)
		withdraw := printedWithdraw(t, errOut)
		require.Equal(t, "mtix decisions withdraw "+res.ShortID+" --reason-code replaced --as "+testAsker, withdraw)
		for _, want := range []string{"warning: " + res.ShortID + " has little background (0 characters)", "the situation", "what was tried",
			"cost and risk of each option", "what happens without an answer", "where the evidence is", "raise again with --as " + testAsker + " and --context-file <file>",
			"mtix decisions show " + res.ShortID} {
			require.Contains(t, errOut, want)
		}
		require.Len(t, res.Warnings, 1)
		require.Contains(t, errOut, res.Warnings[0])

		// The person keeps a card at every step, also when the second raise is refused.
		_, _, err = raiseWith(t, "--context-file", backgroundFile(t, strings.Repeat("b", 32769)))
		require.Error(t, err)
		require.Equal(t, "open", showCard(t, res.ID).State)

		again, errOut, err := raiseWith(t, "--context-file", full)
		require.NoError(t, err)
		require.Empty(t, errOut)
		require.Nil(t, again.Warnings)
		mustDecisions(t, "", strings.Fields(withdraw)[2:]...)
		require.Equal(t, "withdrawn", showCard(t, res.ID).State)
		require.Equal(t, "open", showCard(t, again.ID).State)
	})
	t.Run("with a key: raise again", func(t *testing.T) {
		decisionsFixture(t)
		res, errOut, err := raiseWith(t, "--key", "k:1")
		require.NoError(t, err)
		require.Contains(t, errOut, "raise again with --as "+testAsker+" and the same --key, a new request key and --context-file <file>")
		require.NotContains(t, errOut, "withdraw")
		again, errOut, err := raiseWith(t, "--key", "k:1", "--context-file", full)
		require.NoError(t, err)
		require.Empty(t, errOut)
		require.Equal(t, "superseded", showCard(t, res.ID).State)
		require.Equal(t, "open", showCard(t, again.ID).State)
	})
	t.Run("without --as the commands name no identity", func(t *testing.T) {
		decisionsFixture(t)
		app.authorID = testAsker
		_, errOut, err := runDecisions(t, "", "raise", "TEST-1", "--to", testFounder, "--question", "Which?", "--option", "a=A")
		require.NoError(t, err)
		require.NotContains(t, errOut, "--as")
		mustDecisions(t, "", strings.Fields(printedWithdraw(t, errOut))[2:]...)
	})
	t.Run("a repeat and an agent's decision do not warn", func(t *testing.T) {
		decisionsFixture(t)
		_, _, err := raiseWith(t, "--request-key", "r1")
		require.NoError(t, err)
		repeat, errOut, err := raiseWith(t, "--request-key", "r1")
		require.NoError(t, err)
		require.True(t, repeat.Idempotent)
		require.Empty(t, errOut)
		_, errOut, err = raiseWith(t, "--answerable-by", "any")
		require.NoError(t, err)
		require.Empty(t, errOut)
	})
}
