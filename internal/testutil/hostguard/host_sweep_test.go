// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package hostguard_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/testutil/hostguard"
)

const (
	deadPID = 2147483646
	livePID = 4242
	ownPID  = 7
)

var sweepNow = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

// sweepCfg builds a sweep configuration with an injected clock and a probe in
// which only livePID is alive.
func sweepCfg(stderr *bytes.Buffer) hostguard.SweepConfigForTest {
	return hostguard.SweepConfigForTest{
		Now:     func() time.Time { return sweepNow },
		Alive:   func(pid int, _ string) bool { return pid == livePID },
		OwnPID:  ownPID,
		OwnRoot: "mtix-host-own",
		MaxAge:  6 * time.Hour,
		Stderr:  stderr,
	}
}

// plantRoot creates base/name with a nested file, an optional marker and an mtime.
func plantRoot(t *testing.T, base, name, marker string, age time.Duration) string {
	t.Helper()
	dir := filepath.Join(base, name)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "home", "operator"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "home", "operator", "f.txt"), []byte("x"), 0o600))
	if marker != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, hostguard.OwnerMarkerNameForTest), []byte(marker), 0o600))
	}
	when := sweepNow.Add(-age)
	require.NoError(t, os.Chtimes(dir, when, when))
	return dir
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestSweep_StaleAndLiveRoots_RemovesOnlyReclaimable(t *testing.T) {
	tests := []struct {
		name    string
		dir     string
		marker  string
		age     time.Duration
		removed bool
	}{
		{"dead pid marker is removed", "mtix-host-dead", fmt.Sprintf("%d s1\n", deadPID), time.Minute, true},
		{"dead pid marker without start identity is removed", "mtix-host-dead2", strconv.Itoa(deadPID), time.Minute, true},
		{"live pid marker is kept even when old", "mtix-host-live", fmt.Sprintf("%d s1\n", livePID), 48 * time.Hour, false},
		{"no marker and older than the age is removed", "mtix-host-oldnomarker", "", 7 * time.Hour, true},
		{"no marker and younger than the age is kept", "mtix-host-youngnomarker", "", time.Hour, false},
		{"unparsable marker follows the age rule: old removed", "mtix-host-garbage-old", "not-a-pid\n", 7 * time.Hour, true},
		{"unparsable marker follows the age rule: young kept", "mtix-host-garbage-young", "not-a-pid\n", time.Hour, false},
		{"own root by name is kept even when old and unmarked", "mtix-host-own", "", 48 * time.Hour, false},
		{"marker naming the own pid is kept even if the probe says dead", "mtix-host-ownpid", fmt.Sprintf("%d s1\n", ownPID), 48 * time.Hour, false},
		{"directory outside the prefix is untouched", "other-dead", fmt.Sprintf("%d s1\n", deadPID), 48 * time.Hour, false},
		{"prefix only as a suffix is untouched", "x-mtix-host-dead", fmt.Sprintf("%d s1\n", deadPID), 48 * time.Hour, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := t.TempDir()
			dir := plantRoot(t, base, tt.dir, tt.marker, tt.age)
			var stderr bytes.Buffer
			require.NoError(t, hostguard.SweepForTest(sweepCfg(&stderr), base))
			assert.Equal(t, !tt.removed, exists(dir), "dir %s", tt.dir)
			assert.Empty(t, stderr.String())
		})
	}
}

func TestSweep_SymlinksInsideAndAtThePrefix_AreNeverFollowed(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	targetFile := filepath.Join(outside, "keep.txt")
	require.NoError(t, os.WriteFile(targetFile, []byte("keep"), 0o600))

	stale := plantRoot(t, base, "mtix-host-stale", fmt.Sprintf("%d s1\n", deadPID), time.Minute)
	require.NoError(t, os.Symlink(outside, filepath.Join(stale, "dirlink")))
	require.NoError(t, os.Symlink(targetFile, filepath.Join(stale, "filelink")))
	// A symlink named like a scratch root, pointing at a dead-pid tree outside the base.
	victim := plantRoot(t, outside, "victim", fmt.Sprintf("%d s1\n", deadPID), 48*time.Hour)
	require.NoError(t, os.Symlink(victim, filepath.Join(base, "mtix-host-link")))

	var stderr bytes.Buffer
	require.NoError(t, hostguard.SweepForTest(sweepCfg(&stderr), base))

	assert.False(t, exists(stale), "the stale root itself is reclaimed")
	assert.True(t, exists(targetFile), "a file behind a planted file symlink survives")
	assert.True(t, exists(filepath.Join(victim, "home", "operator", "f.txt")), "a tree behind a planted symlink survives")
	assert.True(t, exists(filepath.Join(base, "mtix-host-link")), "a symlink with the prefix is not a directory and is left alone")
}

func TestSweep_PlainFileWithPrefix_IsUntouched(t *testing.T) {
	base := t.TempDir()
	f := filepath.Join(base, "mtix-host-file")
	require.NoError(t, os.WriteFile(f, []byte("x"), 0o600))
	require.NoError(t, os.Chtimes(f, sweepNow.Add(-48*time.Hour), sweepNow.Add(-48*time.Hour)))
	require.NoError(t, hostguard.SweepForTest(sweepCfg(&bytes.Buffer{}), base))
	assert.True(t, exists(f))
}

func TestSweep_MissingBase_ReturnsErrorAndSweepAndLogOnlyLogs(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	var stderr bytes.Buffer
	cfg := sweepCfg(&stderr)
	require.Error(t, hostguard.SweepForTest(cfg, missing))
	assert.NotPanics(t, func() { hostguard.SweepAndLogForTest(cfg, missing) })
	assert.Contains(t, stderr.String(), "host config isolation sweep:")
}

func TestSweep_RemovalFailure_IsLoggedAndDoesNotStopTheSweep(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	base := t.TempDir()
	locked := plantRoot(t, base, "mtix-host-a-locked", fmt.Sprintf("%d s1\n", deadPID), time.Minute)
	other := plantRoot(t, base, "mtix-host-b-other", fmt.Sprintf("%d s1\n", deadPID), time.Minute)
	inner := filepath.Join(locked, "home", "operator")
	require.NoError(t, os.Chmod(inner, 0o500))
	t.Cleanup(func() { require.NoError(t, os.Chmod(inner, 0o700)) })

	var stderr bytes.Buffer
	hostguard.SweepAndLogForTest(sweepCfg(&stderr), base)

	assert.Contains(t, stderr.String(), "mtix-host-a-locked")
	assert.False(t, exists(other), "a failing neighbour does not stop later roots")
}

func TestProcessAlive_Probe_DistinguishesDeadLiveAndReusedPids(t *testing.T) {
	self := os.Getpid()
	start := hostguard.ProcessStartForTest(self)
	assert.False(t, hostguard.ProcessAliveForTest(deadPID, ""), "nonexistent pid is dead")
	assert.False(t, hostguard.ProcessAliveForTest(0, ""), "pid 0 is never a live owner")
	assert.True(t, hostguard.ProcessAliveForTest(self, ""), "live pid without identity is alive")
	if start == "" {
		t.Skip("no /proc start identity on this platform; pid-only fallback applies")
	}
	assert.True(t, hostguard.ProcessAliveForTest(self, start), "same start identity is alive")
	assert.False(t, hostguard.ProcessAliveForTest(self, start+"0"), "different start identity means the pid was reused")
}

func TestParseStartTime_ProcStatLines_ReturnsFieldTwentyTwo(t *testing.T) {
	tests := []struct {
		name, stat, want string
	}{
		{"plain command", "123 (go) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 99 20 21", "99"},
		{"command with spaces and parens", "123 (a) b (c)) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 77 20", "77"},
		{"truncated line", "123 (go) S 1 2", ""},
		{"no parenthesis", "garbage", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, hostguard.ParseStartTimeForTest(tt.stat))
		})
	}
}

func TestIsolate_NewScratchRoot_WritesOwnerMarkerWithPid(t *testing.T) {
	l := hostguard.Isolate(t)
	data, err := os.ReadFile(filepath.Join(l.Root, hostguard.OwnerMarkerNameForTest))
	require.NoError(t, err)
	want := fmt.Sprintf("%d %s\n", os.Getpid(), hostguard.ProcessStartForTest(os.Getpid()))
	assert.Equal(t, want, string(data))
}

func TestIsolate_StaleSiblingFromKilledBinary_IsReclaimedBeforeNewRoot(t *testing.T) {
	base := os.Getenv(hostguard.OriginalTmpEnv)
	require.NotEmpty(t, base)
	stale := filepath.Join(base, "mtix-host-stale-sweeptest")
	require.NoError(t, os.MkdirAll(filepath.Join(stale, "home"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(stale, "home", "f"), []byte("x"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(stale, hostguard.OwnerMarkerNameForTest), []byte(fmt.Sprintf("%d s\n", deadPID)), 0o600))
	t.Cleanup(func() {
		if exists(stale) {
			assert.NoError(t, hostguard.RemoveTreeForTest(stale))
		}
	})

	hostguard.Isolate(t)

	assert.False(t, exists(stale), "the next run reclaims a killed binary's scratch")
}
