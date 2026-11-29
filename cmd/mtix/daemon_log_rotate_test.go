// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// rotatorFixedClock is the injected clock every rotator test uses.
func rotatorFixedClock() time.Time { return time.Date(2026, 11, 29, 10, 20, 30, 0, time.UTC) }

func newTestRotator(t *testing.T, maxSize int64, keep int) (*daemonLogRotator, string) {
	t.Helper()
	now := rotatorFixedClock()
	return newTestRotatorClock(t, maxSize, keep, &now)
}

// newTestRotatorClock builds a rotator whose clock the test moves through now,
// and whose stderr fallback is a buffer reachable as r.fallback.
func newTestRotatorClock(t *testing.T, maxSize int64, keep int, now *time.Time) (*daemonLogRotator, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "logs")
	r, err := newDaemonLogRotator(dir, maxSize, keep, func() time.Time { return *now })
	require.NoError(t, err)
	r.fallback = &bytes.Buffer{}
	t.Cleanup(func() { require.NoError(t, r.Close()) })
	return r, dir
}

func readLogFile(t *testing.T, dir, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	require.NoError(t, err)
	return string(raw)
}

func logFileExists(dir, name string) bool {
	_, err := os.Lstat(filepath.Join(dir, name))
	return err == nil
}

// dirLogBytes totals daemon.log and every daemon.log.N file in dir.
func dirLogBytes(t *testing.T, dir string) int64 {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var total int64
	for _, e := range entries {
		if _, rotated := rotatedNumber(e.Name()); e.Name() != daemonLogName && !rotated {
			continue
		}
		info, err := e.Info()
		require.NoError(t, err)
		total += info.Size()
	}
	return total
}

func writeLine(t *testing.T, r *daemonLogRotator, line string) {
	t.Helper()
	n, err := r.Write([]byte(line))
	require.NoError(t, err)
	require.Equal(t, len(line), n)
}

func TestDaemonLogRotator_RotatesExactlyAtTheCap(t *testing.T) {
	r, dir := newTestRotator(t, 100, 2)
	first, second, third := strings.Repeat("a", 39)+"\n", strings.Repeat("b", 39)+"\n", strings.Repeat("c", 39)+"\n"
	writeLine(t, r, first)
	writeLine(t, r, second) // 80 bytes: still under the cap, no rotation
	require.False(t, logFileExists(dir, "daemon.log.1"), "no rotation below the cap")
	require.Equal(t, first+second, readLogFile(t, dir, "daemon.log"))

	writeLine(t, r, third) // 80+40 > 100: rotate first
	require.Equal(t, first+second, readLogFile(t, dir, "daemon.log.1"))
	require.Equal(t, third, readLogFile(t, dir, "daemon.log"))
}

func TestDaemonLogRotator_FillingTheCapExactlyDoesNotRotate(t *testing.T) {
	r, dir := newTestRotator(t, 100, 2)
	half := strings.Repeat("x", 49) + "\n"
	writeLine(t, r, half)
	writeLine(t, r, half) // exactly 100 bytes
	require.False(t, logFileExists(dir, "daemon.log.1"))
	require.Equal(t, int64(100), dirLogBytes(t, dir))
}

func TestDaemonLogRotator_KeepsOnlyKeepRotatedFilesAndDropsTheOldest(t *testing.T) {
	r, dir := newTestRotator(t, 50, 2)
	for i := 1; i <= 6; i++ {
		writeLine(t, r, fmt.Sprintf("%02d%s\n", i, strings.Repeat("z", 37))) // 40 bytes: one per file
	}
	require.True(t, strings.HasPrefix(readLogFile(t, dir, "daemon.log"), "06"))
	require.True(t, strings.HasPrefix(readLogFile(t, dir, "daemon.log.1"), "05"))
	require.True(t, strings.HasPrefix(readLogFile(t, dir, "daemon.log.2"), "04"))
	require.False(t, logFileExists(dir, "daemon.log.3"), "keep=2 keeps two rotated files")
}

func TestDaemonLogRotator_SoakStaysWithinMaxSizeTimesKeepPlusOne(t *testing.T) {
	const maxSize, keep = 4096, 3
	r, dir := newTestRotator(t, maxSize, keep)
	logger := slog.New(slog.NewTextHandler(r, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var peak int64
	for i := 0; i < 5000; i++ {
		logger.Debug("sync_export_completed", "event", "sync_export_completed", "board", "tasks.json", "nodes", i, "bytes", i*7)
		if total := dirLogBytes(t, dir); total > peak {
			peak = total
		}
	}
	require.LessOrEqual(t, peak, int64(maxSize*(keep+1)), "daemon log bytes must never pass max_size x (keep+1)")
	require.Greater(t, peak, int64(maxSize*keep), "the soak must actually fill every file, or the bound proves nothing")
	require.True(t, logFileExists(dir, fmt.Sprintf("daemon.log.%d", keep)))
	require.False(t, logFileExists(dir, fmt.Sprintf("daemon.log.%d", keep+1)))
}

func TestDaemonLogRotator_OversizedRecordIsTruncatedToTheCap(t *testing.T) {
	r, dir := newTestRotator(t, 64, 1)
	n, err := r.Write([]byte(strings.Repeat("q", 500) + "\n"))
	require.NoError(t, err)
	require.Equal(t, 501, n, "Write reports the full record as handled, as io.Writer requires")
	got := readLogFile(t, dir, "daemon.log")
	require.Len(t, got, 64)
	require.True(t, strings.HasSuffix(got, "\n"))
}

func TestDaemonLogRotator_FilesAreOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no POSIX file modes")
	}
	dir := filepath.Join(t.TempDir(), "logs")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "daemon.log"), []byte("old\n"), 0o644))
	r, err := newDaemonLogRotator(dir, 40, 2, rotatorFixedClock)
	require.NoError(t, err)
	defer func() { require.NoError(t, r.Close()) }()
	for i := 0; i < 5; i++ {
		writeLine(t, r, strings.Repeat("m", 30)+"\n")
	}
	for _, name := range []string{"daemon.log", "daemon.log.1", "daemon.log.2"} {
		info, err := os.Stat(filepath.Join(dir, name))
		require.NoError(t, err, name)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), name)
	}
}

func TestDaemonLogRotator_NeverFollowsASymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating Windows symlinks requires optional privileges")
	}
	t.Run("live file", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "logs")
		require.NoError(t, os.MkdirAll(dir, 0o700))
		victim := filepath.Join(t.TempDir(), "victim.txt")
		require.NoError(t, os.WriteFile(victim, []byte("untouched\n"), 0o600))
		require.NoError(t, os.Symlink(victim, filepath.Join(dir, "daemon.log")))
		r, err := newDaemonLogRotator(dir, 1000, 2, rotatorFixedClock)
		require.NoError(t, err)
		_, err = r.Write([]byte("must not land in the victim\n"))
		require.ErrorContains(t, err, "not a regular file")
		raw, rerr := os.ReadFile(victim)
		require.NoError(t, rerr)
		require.Equal(t, "untouched\n", string(raw))
	})
	t.Run("rotated slot", func(t *testing.T) {
		r, dir := newTestRotator(t, 50, 2)
		victim := filepath.Join(t.TempDir(), "victim.txt")
		require.NoError(t, os.WriteFile(victim, []byte("untouched\n"), 0o600))
		writeLine(t, r, strings.Repeat("a", 39)+"\n")
		require.NoError(t, os.Symlink(victim, filepath.Join(dir, "daemon.log.1")))
		writeLine(t, r, strings.Repeat("b", 39)+"\n") // rotates onto the symlinked slot
		raw, err := os.ReadFile(victim)
		require.NoError(t, err)
		require.Equal(t, "untouched\n", string(raw), "rotation replaces the link, it never writes through it")
		info, err := os.Lstat(filepath.Join(dir, "daemon.log.1"))
		require.NoError(t, err)
		require.True(t, info.Mode().IsRegular())
	})
}

func TestDaemonLogRotator_PrunesFilesBeyondKeepAtOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	for _, name := range []string{"daemon.log.1", "daemon.log.2", "daemon.log.3", "daemon.log.4", "daemon.log.12", "daemon.log.1x", "daemon.log.rotation.json", "daemon.out.log"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("x\n"), 0o600))
	}
	r, err := newDaemonLogRotator(dir, 1000, 2, rotatorFixedClock)
	require.NoError(t, err)
	defer func() { require.NoError(t, r.Close()) }()
	writeLine(t, r, "hello\n")
	for _, gone := range []string{"daemon.log.3", "daemon.log.4", "daemon.log.12"} {
		require.False(t, logFileExists(dir, gone), gone)
	}
	for _, kept := range []string{"daemon.log.1", "daemon.log.2", "daemon.log.1x", "daemon.log.rotation.json", "daemon.out.log"} {
		require.True(t, logFileExists(dir, kept), kept)
	}
}

func TestDaemonLogRotator_OpensLazilyAndReopensAfterClose(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	r, err := newDaemonLogRotator(dir, 1000, 2, rotatorFixedClock)
	require.NoError(t, err)
	_, statErr := os.Stat(dir)
	require.True(t, os.IsNotExist(statErr), "nothing is created before the first write")
	require.NoError(t, r.Close(), "closing an unopened rotator is a no-op")
	writeLine(t, r, "one\n")
	require.NoError(t, r.Close())
	writeLine(t, r, "two\n")
	require.NoError(t, r.Close())
	require.Equal(t, "one\ntwo\n", readLogFile(t, dir, "daemon.log"))
}

func TestNewDaemonLogRotator_InvalidArguments(t *testing.T) {
	tests := []struct {
		name    string
		maxSize int64
		keep    int
		clock   func() time.Time
	}{
		{"tiny cap", 1, 2, rotatorFixedClock},
		{"zero keep", 100, 0, rotatorFixedClock},
		{"no clock", 100, 2, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := newDaemonLogRotator(t.TempDir(), tt.maxSize, tt.keep, tt.clock)
			require.Error(t, err)
		})
	}
}

// A rotation that cannot complete is recorded for doctor, never loses the
// line, and the record clears itself after the next good rotation.
func TestDaemonLogRotator_RotationFailureIsRecordedAndClears(t *testing.T) {
	now := rotatorFixedClock()
	r, dir := newTestRotatorClock(t, 50, 1, &now)
	writeLine(t, r, strings.Repeat("a", 39)+"\n")
	blocker := filepath.Join(dir, "daemon.log.1")
	require.NoError(t, os.MkdirAll(filepath.Join(blocker, "inner"), 0o700)) // a non-empty directory cannot be replaced

	_, err := r.Write([]byte(strings.Repeat("b", 39) + "\n"))
	require.Error(t, err, "the failure is returned to the writer")
	require.Equal(t, strings.Repeat("a", 39)+"\n"+strings.Repeat("b", 39)+"\n", readLogFile(t, dir, "daemon.log"), "the line is kept")

	var state daemonLogRotationState
	require.NoError(t, json.Unmarshal([]byte(readLogFile(t, dir, daemonLogStateName)), &state))
	require.Equal(t, "2026-11-29T10:20:30Z", state.FailedAt, "the failure time comes from the injected clock")
	require.NotEmpty(t, state.Error)
	info, err := os.Stat(filepath.Join(dir, daemonLogStateName))
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	require.NoError(t, os.Remove(filepath.Join(blocker, "inner")))
	require.NoError(t, os.Remove(blocker))
	now = now.Add(2 * daemonLogRotateBackoff)
	writeLine(t, r, strings.Repeat("c", 39)+"\n")
	require.False(t, logFileExists(dir, daemonLogStateName), "a successful rotation clears the failure record")
	require.Equal(t, strings.Repeat("c", 39)+"\n", readLogFile(t, dir, "daemon.log"))
	require.True(t, logFileExists(dir, "daemon.log.1"))
}

func TestDaemonLogRotator_RotatedNumber(t *testing.T) {
	tests := map[string]struct {
		n  int
		ok bool
	}{
		"daemon.log.1": {1, true}, "daemon.log.20": {20, true}, "daemon.log": {0, false},
		"daemon.log.": {0, false}, "daemon.log.x": {0, false}, "daemon.log.1x": {0, false},
		"daemon.log.-1": {0, false}, "daemon.out.log.1": {0, false}, "daemon.log.rotation.json": {0, false},
	}
	for name, want := range tests {
		t.Run(name, func(t *testing.T) {
			n, ok := rotatedNumber(name)
			require.Equal(t, want.ok, ok)
			require.Equal(t, want.n, n)
		})
	}
}
