// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package hostguard_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

// plantRoot creates base/name with a nested file and the given mtime.
func plantRoot(t *testing.T, base, name string, age time.Duration) string {
	t.Helper()
	dir := filepath.Join(base, name)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "home", "operator"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "home", "operator", "f.txt"), []byte("x"), 0o600))
	when := sweepNow.Add(-age)
	require.NoError(t, os.Chtimes(dir, when, when))
	return dir
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func owned(pid int, start string) string { return fmt.Sprintf("mtix-host-%d-%s-123456", pid, start) }

func TestSweep_StaleAndLiveRoots_RemovesOnlyReclaimable(t *testing.T) {
	tests := []struct {
		name    string
		dir     string
		age     time.Duration
		removed bool
	}{
		{"dead pid in name is removed", owned(deadPID, "55"), time.Minute, true},
		{"dead pid with unknown start is removed", owned(deadPID, "0"), time.Minute, true},
		{"live pid in name is kept even when old", owned(livePID, "55"), 48 * time.Hour, false},
		{"old name format older than the age is removed", "mtix-host-123456", 7 * time.Hour, true},
		{"old name format younger than the age is kept", "mtix-host-123456", time.Hour, false},
		{"age exactly at the limit is kept", "mtix-host-123456", 6 * time.Hour, false},
		{"age one second past the limit is removed", "mtix-host-123456", 6*time.Hour + time.Second, true},
		{"pid zero is unparsable: old removed", owned(0, "1"), 7 * time.Hour, true},
		{"pid zero is unparsable: young kept", owned(0, "1"), time.Hour, false},
		{"negative pid is unparsable: old removed", "mtix-host--5-1-123456", 7 * time.Hour, true},
		{"negative pid is unparsable: young kept", "mtix-host--5-1-123456", time.Hour, false},
		{"non numeric pid is unparsable: young kept", "mtix-host-abc-1-123456", time.Hour, false},
		{"empty start is unparsable: young kept", "mtix-host-" + fmt.Sprint(deadPID) + "--123456", time.Hour, false},
		{"missing random part is unparsable: young kept", "mtix-host-" + fmt.Sprint(deadPID) + "-1", time.Hour, false},
		{"own root by name is kept even when old", "mtix-host-own", 48 * time.Hour, false},
		{"name carrying the own pid is kept even if the probe says dead", owned(ownPID, "1"), 48 * time.Hour, false},
		{"directory outside the prefix is untouched", "other-" + owned(deadPID, "1"), 48 * time.Hour, false},
		{"prefix only as a suffix is untouched", "x-" + owned(deadPID, "1"), 48 * time.Hour, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := t.TempDir()
			dir := plantRoot(t, base, tt.dir, tt.age)
			var stderr bytes.Buffer
			require.NoError(t, hostguard.SweepForTest(sweepCfg(&stderr), base))
			assert.Equal(t, !tt.removed, exists(dir), "dir %s", tt.dir)
			assert.Empty(t, stderr.String())
		})
	}
}

func TestParseOwnerName_Names_ReturnsPidAndStart(t *testing.T) {
	tests := []struct {
		name      string
		in        string
		wantPID   int
		wantStart string
		wantOK    bool
	}{
		{"full name", "mtix-host-42-9001-8812", 42, "9001", true},
		{"unknown start", "mtix-host-42-0-8812", 42, "", true},
		{"old format", "mtix-host-8812", 0, "", false},
		{"pid zero", "mtix-host-0-1-2", 0, "", false},
		{"negative pid", "mtix-host--3-1-2", 0, "", false},
		{"empty random", "mtix-host-42-1-", 0, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pid, start, ok := hostguard.ParseOwnerNameForTest(tt.in)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantPID, pid)
			assert.Equal(t, tt.wantStart, start)
		})
	}
}

func TestSweep_SymlinksInsideAndAtThePrefix_AreNeverFollowed(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	targetFile := filepath.Join(outside, "keep.txt")
	require.NoError(t, os.WriteFile(targetFile, []byte("keep"), 0o600))

	stale := plantRoot(t, base, owned(deadPID, "1"), time.Minute)
	require.NoError(t, os.Symlink(outside, filepath.Join(stale, "dirlink")))
	require.NoError(t, os.Symlink(targetFile, filepath.Join(stale, "filelink")))
	// A symlink named like a dead scratch root, pointing at a tree outside the base.
	victim := plantRoot(t, outside, "victim", 48*time.Hour)
	require.NoError(t, os.Symlink(victim, filepath.Join(base, owned(deadPID, "2"))))

	var stderr bytes.Buffer
	require.NoError(t, hostguard.SweepForTest(sweepCfg(&stderr), base))

	assert.False(t, exists(stale), "the stale root itself is reclaimed")
	assert.True(t, exists(targetFile), "a file behind a planted file symlink survives")
	assert.True(t, exists(filepath.Join(victim, "home", "operator", "f.txt")), "a tree behind a planted symlink survives")
	assert.True(t, exists(filepath.Join(base, owned(deadPID, "2"))), "a symlink with the prefix is not a directory and is left alone")
}

func TestSweep_PlainFileWithPrefix_IsUntouched(t *testing.T) {
	base := t.TempDir()
	f := filepath.Join(base, owned(deadPID, "1"))
	require.NoError(t, os.WriteFile(f, []byte("x"), 0o600))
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

func TestSweep_RemovalFailure_IsReturnedLoggedAndDoesNotStopTheSweep(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	base := t.TempDir()
	locked := plantRoot(t, base, "mtix-host-"+fmt.Sprint(deadPID)+"-1-aaa", time.Minute)
	other := plantRoot(t, base, "mtix-host-"+fmt.Sprint(deadPID-1)+"-1-bbb", time.Minute)
	inner := filepath.Join(locked, "home", "operator")
	require.NoError(t, os.Chmod(inner, 0o500))
	t.Cleanup(func() { require.NoError(t, os.Chmod(inner, 0o700)) })

	err := hostguard.SweepForTest(sweepCfg(&bytes.Buffer{}), base)
	require.Error(t, err)
	assert.Contains(t, err.Error(), filepath.Base(locked))

	var stderr bytes.Buffer
	hostguard.SweepAndLogForTest(sweepCfg(&stderr), base)
	assert.Contains(t, stderr.String(), filepath.Base(locked))
	assert.False(t, exists(other), "a failing neighbour does not stop later roots")
}

func TestProcessAlive_Probe_DistinguishesDeadLiveAndReusedPids(t *testing.T) {
	self := os.Getpid()
	start := hostguard.ProcessStartForTest(self)
	assert.False(t, hostguard.ProcessAliveForTest(deadPID, ""), "nonexistent pid is dead")
	assert.False(t, hostguard.ProcessAliveForTest(0, ""), "pid 0 is never a live owner")
	assert.False(t, hostguard.ProcessAliveForTest(-1, ""), "a negative pid is never a live owner")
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

func TestIsolate_NewScratchRoot_NameEncodesOwnerAndHoldsNoMarkerFile(t *testing.T) {
	l := hostguard.Isolate(t)
	start := hostguard.ProcessStartForTest(os.Getpid())
	if start == "" {
		start = "0"
	}
	assert.True(t, strings.HasPrefix(filepath.Base(l.Root), fmt.Sprintf("mtix-host-%d-%s-", os.Getpid(), start)), filepath.Base(l.Root))
	entries, err := os.ReadDir(l.Root)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.ElementsMatch(t, []string{"home", "tmp"}, names, "no file may be added at the root of a scratch tree")
}

func TestIsolate_StaleSiblingFromKilledBinary_IsReclaimedBeforeNewRoot(t *testing.T) {
	base := os.Getenv(hostguard.OriginalTmpEnv)
	require.NotEmpty(t, base)
	stale := filepath.Join(base, owned(deadPID, "1")+"-sweeptest")
	require.NoError(t, os.MkdirAll(filepath.Join(stale, "home"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(stale, "home", "f"), []byte("x"), 0o600))
	t.Cleanup(func() {
		if exists(stale) {
			assert.NoError(t, hostguard.RemoveTreeForTest(stale))
		}
	})

	hostguard.Isolate(t)

	assert.False(t, exists(stale), "the next run reclaims a killed binary's scratch")
}
