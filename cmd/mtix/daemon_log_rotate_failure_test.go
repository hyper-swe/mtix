// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func fallbackText(r *daemonLogRotator) string { return r.fallback.(*bytes.Buffer).String() }

func readState(t *testing.T, dir string) daemonLogRotationState {
	t.Helper()
	var st daemonLogRotationState
	require.NoError(t, json.Unmarshal([]byte(readLogFile(t, dir, daemonLogStateName)), &st))
	return st
}

func skipWithoutSymlinks(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("creating Windows symlinks requires optional privileges")
	}
}

// MTIX-259.2 review S2: a file that cannot be opened must not swallow the line.
func TestDaemonLogRotator_OpenFailureFallsBackToStderrAndRecordsOnce(t *testing.T) {
	now := rotatorFixedClock()
	r, dir := newTestRotatorClock(t, 1000, 2, &now)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, daemonLogName, "inner"), 0o700)) // a directory where the file belongs

	n, err := r.Write([]byte("line one\n"))
	require.ErrorContains(t, err, "not a regular file")
	require.Equal(t, 9, n)
	require.Equal(t, "line one\n", fallbackText(r), "the line reaches stderr, the supervisor capture")
	first := readState(t, dir)
	require.Equal(t, "2026-11-29T10:20:30Z", first.FailedAt)
	require.Contains(t, first.Error, "not a regular file")

	now = now.Add(time.Hour)
	_, err = r.Write([]byte("line two\n"))
	require.Error(t, err)
	require.Equal(t, "line one\nline two\n", fallbackText(r))
	require.Equal(t, first, readState(t, dir), "the same failure is recorded once, not rewritten on every line")

	require.NoError(t, os.Remove(filepath.Join(dir, daemonLogName, "inner")))
	require.NoError(t, os.Remove(filepath.Join(dir, daemonLogName)))
	_, err = r.Write([]byte("line three\n"))
	require.NoError(t, err)
	require.Equal(t, "line three\n", readLogFile(t, dir, daemonLogName))
	require.False(t, logFileExists(dir, daemonLogStateName), "an open failure clears once the file opens")
}

func TestDaemonLogRotator_UnwritableLiveFileFallsBackToStderr(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs POSIX modes and a non-root user")
	}
	r, dir := newTestRotator(t, 1000, 2)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	live := filepath.Join(dir, daemonLogName)
	require.NoError(t, os.WriteFile(live, []byte("old\n"), 0o400))
	require.NoError(t, os.Chmod(live, 0o400))
	_, err := r.Write([]byte("kept\n"))
	require.Error(t, err)
	require.Equal(t, "kept\n", fallbackText(r))
	require.Contains(t, readState(t, dir).Error, "permission denied")
}

// A regular file where the logs directory belongs is refused, not followed.
func TestDaemonLogRotator_RefusesALogsDirectoryThatIsASymlink(t *testing.T) {
	skipWithoutSymlinks(t)
	elsewhere := t.TempDir()
	parent := t.TempDir()
	dir := filepath.Join(parent, "logs")
	require.NoError(t, os.Symlink(elsewhere, dir))
	now := rotatorFixedClock()
	r, err := newDaemonLogRotator(dir, 1000, 2, func() time.Time { return now })
	require.NoError(t, err)
	r.fallback = &bytes.Buffer{}

	n, err := r.Write([]byte("not through the link\n"))
	require.ErrorContains(t, err, "not a real directory")
	require.Equal(t, 21, n)
	require.Equal(t, "not through the link\n", fallbackText(r))
	entries, rerr := os.ReadDir(elsewhere)
	require.NoError(t, rerr)
	require.Empty(t, entries, "neither the log nor the failure record may land behind the link")
}

// Review S3: a failing rotation must not delete history, and backs off.
func TestDaemonLogRotator_FailingRotationKeepsHistoryAndBacksOff(t *testing.T) {
	now := rotatorFixedClock()
	r, dir := newTestRotatorClock(t, 50, 3, &now)
	line := func(c string) string { return strings.Repeat(c, 39) + "\n" }
	for _, c := range []string{"a", "b", "c"} { // a is rotated to .2, b to .1, c is live
		writeLine(t, r, line(c))
	}
	require.Equal(t, line("a"), readLogFile(t, dir, "daemon.log.2"))
	require.Equal(t, line("b"), readLogFile(t, dir, "daemon.log.1"))

	aside := filepath.Join(dir, daemonLogName+daemonLogRotatingSuffix)
	require.NoError(t, os.MkdirAll(filepath.Join(aside, "inner"), 0o700)) // the live file cannot be moved aside
	_, err := r.Write([]byte(line("d")))
	require.Error(t, err, "the failing rotation is reported once")
	for _, c := range []string{"e", "f"} {
		_, err := r.Write([]byte(line(c)))
		require.NoError(t, err, "later lines are backed off, not retried")
	}
	require.Equal(t, line("a"), readLogFile(t, dir, "daemon.log.2"), "history survives a failing rotation")
	require.Equal(t, line("b"), readLogFile(t, dir, "daemon.log.1"), "history survives a failing rotation")
	require.False(t, logFileExists(dir, "daemon.log.3"))
	require.Equal(t, line("c")+line("d")+line("e")+line("f"), readLogFile(t, dir, "daemon.log"), "no line is lost")
	require.Equal(t, "2026-11-29T10:20:30Z", readState(t, dir).FailedAt)

	// Inside the back-off window the rotation is not attempted even once the cause is gone.
	require.NoError(t, os.Remove(filepath.Join(aside, "inner")))
	require.NoError(t, os.Remove(aside))
	writeLine(t, r, line("g"))
	require.Equal(t, line("b"), readLogFile(t, dir, "daemon.log.1"), "no retry inside the back-off window")

	now = now.Add(daemonLogRotateBackoff + time.Second)
	writeLine(t, r, line("h"))
	require.Equal(t, line("h"), readLogFile(t, dir, "daemon.log"))
	require.Equal(t, line("c")+line("d")+line("e")+line("f")+line("g"), readLogFile(t, dir, "daemon.log.1"))
	require.Equal(t, line("b"), readLogFile(t, dir, "daemon.log.2"))
	require.False(t, logFileExists(dir, daemonLogStateName))
}

// Review S3: only the process that holds the daemon lock may rotate.
func TestDaemonLogRotator_HeldRotatorOnlyWritesToStderrUntilArmed(t *testing.T) {
	owner, dir := newTestRotator(t, 50, 2)
	loser, err := newDaemonLogRotator(dir, 50, 2, rotatorFixedClock)
	require.NoError(t, err)
	loser.fallback = &bytes.Buffer{}
	loser.holdUntilArmed()

	writeLine(t, owner, strings.Repeat("o", 39)+"\n")
	for i := 0; i < 5; i++ { // a held rotator never rotates the owner's files
		writeLine(t, loser, strings.Repeat("l", 39)+"\n")
	}
	require.Equal(t, 5, strings.Count(fallbackText(loser), "l"+strings.Repeat("l", 38)+"\n"))
	require.Equal(t, strings.Repeat("o", 39)+"\n", readLogFile(t, dir, "daemon.log"))
	require.False(t, logFileExists(dir, "daemon.log.1"))
	require.False(t, logFileExists(dir, daemonLogStateName))

	loser.Arm()
	writeLine(t, loser, strings.Repeat("l", 39)+"\n")
	require.True(t, logFileExists(dir, "daemon.log.1"), "an armed rotator rotates")
	require.NoError(t, loser.Close())
}

// Review S3: kill the post-open swap check with a swap between check and open.
func TestDaemonLogRotator_RefusesAFileSwappedInBetweenCheckAndOpen(t *testing.T) {
	skipWithoutSymlinks(t)
	r, dir := newTestRotator(t, 1000, 2)
	victim := filepath.Join(t.TempDir(), "victim.txt")
	require.NoError(t, os.WriteFile(victim, []byte("untouched\n"), 0o600))
	r.afterCheck = func() { require.NoError(t, os.Symlink(victim, filepath.Join(dir, daemonLogName))) }

	_, err := r.Write([]byte("must not reach the victim\n"))
	require.ErrorContains(t, err, "changed while it was opened")
	raw, rerr := os.ReadFile(victim)
	require.NoError(t, rerr)
	require.Equal(t, "untouched\n", string(raw))
	require.Equal(t, "must not reach the victim\n", fallbackText(r))
	require.Nil(t, r.f, "the swapped file is not kept open")
}

// Review S3: the record is written atomically, never through a link, always 0600.
func TestDaemonLogRotator_FailureRecordReplacesALinkAndIsOwnerOnly(t *testing.T) {
	skipWithoutSymlinks(t)
	for _, kind := range []string{"symlink", "old 0644 file"} {
		t.Run(kind, func(t *testing.T) {
			r, dir := newTestRotator(t, 50, 1)
			writeLine(t, r, strings.Repeat("a", 39)+"\n")
			victim := filepath.Join(t.TempDir(), "victim.json")
			require.NoError(t, os.WriteFile(victim, []byte("untouched\n"), 0o600))
			state := filepath.Join(dir, daemonLogStateName)
			if kind == "symlink" {
				require.NoError(t, os.Symlink(victim, state))
			} else {
				require.NoError(t, os.WriteFile(state, []byte("old\n"), 0o644))
				require.NoError(t, os.Chmod(state, 0o644))
			}
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "daemon.log.1", "inner"), 0o700)) // makes the rotation fail

			_, err := r.Write([]byte(strings.Repeat("b", 39) + "\n"))
			require.Error(t, err)
			raw, rerr := os.ReadFile(victim)
			require.NoError(t, rerr)
			require.Equal(t, "untouched\n", string(raw), "the link is replaced, never written through")
			info, serr := os.Lstat(state)
			require.NoError(t, serr)
			require.True(t, info.Mode().IsRegular())
			require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
			require.NotEmpty(t, readState(t, dir).Error)
			leftovers, gerr := filepath.Glob(filepath.Join(dir, daemonLogStateName+".*.tmp"))
			require.NoError(t, gerr)
			require.Empty(t, leftovers, "no temp file is left behind")
		})
	}
}
