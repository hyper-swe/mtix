// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

// rotationDoctorProject makes a .mtix with a 64 KiB x (1+1) cap: limit 131072 bytes.
func rotationDoctorProject(t *testing.T) (mtixDir, logs string, cfg *service.ConfigService) {
	t.Helper()
	mtixDir = filepath.Join(t.TempDir(), ".mtix")
	logs = filepath.Join(mtixDir, "logs")
	require.NoError(t, os.MkdirAll(logs, 0o700))
	var err error
	cfg, err = service.NewConfigService(filepath.Join(mtixDir, "config.yaml"))
	require.NoError(t, err)
	_, err = cfg.Set("daemon.log.max_size", "64KiB")
	require.NoError(t, err)
	_, err = cfg.Set("daemon.log.keep", "1")
	require.NoError(t, err)
	return mtixDir, logs, cfg
}

func sizedLog(t *testing.T, dir, name string, size int64) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	require.NoError(t, f.Truncate(size))
	require.NoError(t, f.Close())
}

func runRotationRegistry(t *testing.T, mtixDir string, cfg *service.ConfigService) []service.DoctorResult {
	t.Helper()
	saveAndResetApp(t)
	app.mtixDir, app.configSvc = mtixDir, cfg
	svc := service.NewDoctorService(service.DoctorOptions{})
	require.NoError(t, registerDaemonLogRotationCheck(svc))
	rows, err := svc.Run(t.Context(), service.DoctorRunOptions{Fix: true})
	require.NoError(t, err)
	return rows
}

// MTIX-259.2 story 3: oversize is judged against max_size x (keep+1), strictly above.
func TestDoctorDaemonLogRotation_ThresholdIsMaxSizeTimesKeepPlusOne(t *testing.T) {
	const limit = 2 * 64 * 1024
	tests := []struct {
		name   string
		live   int64
		rotate int64
		want   service.DoctorStatus
	}{
		{"well under", 100, 0, service.DoctorPass},
		{"exactly at the limit", 64 * 1024, 64 * 1024, service.DoctorPass},
		{"one byte over", 64*1024 + 1, 64 * 1024, service.DoctorWarn},
		{"over through the live file alone", limit + 1, 0, service.DoctorWarn},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mtixDir, logs, cfg := rotationDoctorProject(t)
			sizedLog(t, logs, "daemon.log", tt.live)
			if tt.rotate > 0 {
				sizedLog(t, logs, "daemon.log.1", tt.rotate)
			}
			rows := runRotationRegistry(t, mtixDir, cfg)
			require.Len(t, rows, 1)
			require.Equal(t, "daemon.log.rotation", rows[0].ID)
			require.Equal(t, tt.want, rows[0].Status, rows[0].Detail)
			require.EqualValues(t, limit, rows[0].Data["limit_bytes"])
			require.EqualValues(t, tt.live+tt.rotate, rows[0].Data["total_bytes"])
			if tt.want == service.DoctorPass {
				require.Empty(t, rows[0].Fix)
				return
			}
			require.Contains(t, rows[0].Detail, "131072")
			require.Contains(t, rows[0].Fix, "mtix config set daemon.log.max_size")
			require.Contains(t, rows[0].Fix, "mtix config set daemon.log.keep")
			require.Contains(t, rows[0].Fix, "mtix daemon stop")
			require.Contains(t, rows[0].Fix, "mtix daemon start")
		})
	}
}

func TestDoctorDaemonLogRotation_CountsRotatedFilesBeyondKeep(t *testing.T) {
	mtixDir, logs, cfg := rotationDoctorProject(t) // keep=1; leftovers from a larger keep still occupy disk
	sizedLog(t, logs, "daemon.log", 1000)
	sizedLog(t, logs, "daemon.log.1", 40*1024)
	sizedLog(t, logs, "daemon.log.2", 100*1024)        // beyond keep=1; the live file and .1 alone stay under the limit
	sizedLog(t, logs, "daemon.out.log", 100*1024*1024) // the supervisor capture is a different row, never counted here
	rows := runRotationRegistry(t, mtixDir, cfg)
	require.Len(t, rows, 1)
	require.Equal(t, service.DoctorWarn, rows[0].Status)
	require.EqualValues(t, 1000+140*1024, rows[0].Data["total_bytes"])
	require.EqualValues(t, 3, rows[0].Data["files"])
}

// MTIX-259.2 story 3: a recorded rotation failure surfaces with the exact fix.
func TestDoctorDaemonLogRotation_RecordedFailureWarnsWithFix(t *testing.T) {
	mtixDir, logs, cfg := rotationDoctorProject(t)
	sizedLog(t, logs, "daemon.log", 100)
	require.NoError(t, os.WriteFile(filepath.Join(logs, daemonLogStateName),
		[]byte(`{"failed_at":"2026-11-29T10:20:30Z","error":"rotate daemon.log: permission denied"}`+"\n"), 0o600))
	rows := runRotationRegistry(t, mtixDir, cfg)
	require.Len(t, rows, 1)
	require.Equal(t, service.DoctorWarn, rows[0].Status)
	require.Contains(t, rows[0].Detail, "the last rotation or open failed at 2026-11-29T10:20:30Z")
	require.Contains(t, rows[0].Detail, "permission denied")
	require.Contains(t, rows[0].Fix, "daemon.log.rotation.json")
	require.Contains(t, rows[0].Fix, "mtix daemon stop")
	require.Equal(t, true, rows[0].Data["rotation_failed"])
	require.Equal(t, "2026-11-29T10:20:30Z", rows[0].Data["failed_at"])
	require.True(t, logFileExists(logs, daemonLogStateName), "doctor --fix must not delete the record")
}

func TestDoctorDaemonLogRotation_UnreadableFailureRecordStillWarns(t *testing.T) {
	mtixDir, logs, cfg := rotationDoctorProject(t)
	sizedLog(t, logs, "daemon.log", 100)
	require.NoError(t, os.WriteFile(filepath.Join(logs, daemonLogStateName), []byte("not json"), 0o600))
	rows := runRotationRegistry(t, mtixDir, cfg)
	require.Len(t, rows, 1)
	require.Equal(t, service.DoctorWarn, rows[0].Status)
	require.Contains(t, rows[0].Detail, "could not be read")
}

// The real rotator and doctor agree: a rotation that fails is what doctor reports.
func TestDoctorDaemonLogRotation_ReportsAFailureTheRotatorRecorded(t *testing.T) {
	mtixDir, logs, cfg := rotationDoctorProject(t)
	r, err := newDaemonLogRotator(logs, 50, 1, rotatorFixedClock)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, r.Close()) })
	writeLine(t, r, strings.Repeat("a", 39)+"\n")
	require.NoError(t, os.MkdirAll(filepath.Join(logs, "daemon.log.1", "inner"), 0o700))
	_, werr := r.Write([]byte(strings.Repeat("b", 39) + "\n"))
	require.Error(t, werr)

	rows := runRotationRegistry(t, mtixDir, cfg)
	require.Len(t, rows, 1)
	require.Equal(t, service.DoctorWarn, rows[0].Status)
	require.Contains(t, rows[0].Detail, "2026-11-29T10:20:30Z")
}

// A healthy daemon at the default level may never have logged: the row must
// still be there and pass, or the documented verify step could never succeed.
func TestDoctorDaemonLogRotation_NoOwnLogYetIsAnExplicitPass(t *testing.T) {
	mtixDir, logs, cfg := rotationDoctorProject(t)
	sizedLog(t, logs, "daemon.out.log", 10) // supervisor capture only
	noLogs := filepath.Join(t.TempDir(), ".mtix")
	for name, dir := range map[string]string{"capture only": mtixDir, "no logs directory": noLogs} {
		rows := runRotationRegistry(t, dir, cfg)
		require.Len(t, rows, 1, name)
		require.Equal(t, "daemon.log.rotation", rows[0].ID, name)
		require.Equal(t, service.DoctorPass, rows[0].Status, name)
		require.Contains(t, rows[0].Detail, "no daemon own log has been written yet", name)
		require.EqualValues(t, 0, rows[0].Data["files"], name)
		require.EqualValues(t, 131072, rows[0].Data["limit_bytes"], name)
		require.Empty(t, rows[0].Fix, name)
	}
	require.NoDirExists(t, filepath.Join(noLogs, "logs"), "doctor must not create the log directory")
}

func TestDoctorDaemonLogRotation_SymlinkedLogsDirectoryWarnsAndIsNotFollowed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating Windows symlinks requires optional privileges")
	}
	mtixDir, logs, cfg := rotationDoctorProject(t)
	elsewhere := t.TempDir()
	sizedLog(t, elsewhere, "daemon.log", 10*1024*1024)
	require.NoError(t, os.Remove(logs))
	require.NoError(t, os.Symlink(elsewhere, logs))
	rows := runRotationRegistry(t, mtixDir, cfg)
	require.Len(t, rows, 1)
	require.Equal(t, service.DoctorWarn, rows[0].Status)
	require.Contains(t, rows[0].Detail, "not regular files, not counted: logs")
	require.EqualValues(t, 0, rows[0].Data["total_bytes"])
}

// The fix is a command an agent can run, computed from the current values.
func TestDoctorDaemonLogRotation_FixIsConcreteAndComputedFromCurrentValues(t *testing.T) {
	mtixDir, logs, cfg := rotationDoctorProject(t) // 64KiB, keep 1: at the minimum size
	sizedLog(t, logs, "daemon.log", 64*1024+1)
	sizedLog(t, logs, "daemon.log.1", 64*1024)
	rows := runRotationRegistry(t, mtixDir, cfg)
	require.Equal(t, service.DoctorWarn, rows[0].Status)
	require.Contains(t, rows[0].Fix, "mtix config set daemon.log.max_size 64KiB && mtix config set daemon.log.keep 1 && mtix daemon stop && mtix daemon start")
	require.Contains(t, rows[0].Fix, "rm -- .mtix/logs/daemon.log.1")
	require.NotContains(t, rows[0].Fix, "<")

	big, err := service.NewConfigService(filepath.Join(t.TempDir(), "config.yaml"))
	require.NoError(t, err)
	_, err = big.Set("daemon.log.max_size", "4MiB")
	require.NoError(t, err)
	_, err = big.Set("daemon.log.keep", "2")
	require.NoError(t, err)
	realDir := filepath.Join(t.TempDir(), ".mtix")
	require.NoError(t, os.MkdirAll(filepath.Join(realDir, "logs"), 0o700))
	for _, n := range []string{"daemon.log", "daemon.log.1", "daemon.log.2", "daemon.log.3"} { // .3 is beyond keep
		sizedLog(t, filepath.Join(realDir, "logs"), n, 4*1024*1024)
	}
	rows = runRotationRegistry(t, realDir, big)
	require.Equal(t, service.DoctorWarn, rows[0].Status)
	require.Contains(t, rows[0].Fix, "mtix config set daemon.log.max_size 2MiB && mtix config set daemon.log.keep 2 &&")
	require.Contains(t, rows[0].Fix, "rm -- .mtix/logs/daemon.log.3")
}

func TestDoctorDaemonLogRotation_FailureFixNamesTheRecordedCause(t *testing.T) {
	mtixDir, logs, cfg := rotationDoctorProject(t)
	sizedLog(t, logs, "daemon.log", 100)
	require.NoError(t, os.WriteFile(filepath.Join(logs, daemonLogStateName),
		[]byte(`{"failed_at":"2026-11-29T10:20:30Z","error":"open daemon.log: permission denied"}`+"\n"), 0o600))
	rows := runRotationRegistry(t, mtixDir, cfg)
	require.Contains(t, rows[0].Fix, "The recorded cause: open daemon.log: permission denied.")
	require.Contains(t, rows[0].Fix, "mtix daemon stop && mtix daemon start")
	require.Contains(t, rows[0].Fix, "rm -- .mtix/logs/daemon.log.rotation.json")
	require.NotContains(t, rows[0].Fix, "mtix config set", "a failure is not fixed by a lower cap")
}

func TestFormatDaemonLogSize_RoundTripsThroughTheParser(t *testing.T) {
	for _, n := range []int64{64 << 10, 1 << 20, 5 << 20, 1 << 30, 100000, 3 << 10} {
		got, err := service.ParseDaemonLogMaxSize(formatDaemonLogSize(n))
		if n >= service.MinDaemonLogMaxSize {
			require.NoError(t, err)
			require.Equal(t, n, got)
		}
	}
	require.Equal(t, "5MiB", formatDaemonLogSize(5<<20))
	require.Equal(t, "2GiB", formatDaemonLogSize(2<<30))
	require.Equal(t, "96KiB", formatDaemonLogSize(96<<10))
	require.Equal(t, "100000", formatDaemonLogSize(100000))
}

func TestDoctorDaemonLogRotation_DefaultsApplyWithoutConfig(t *testing.T) {
	mtixDir, logs, _ := rotationDoctorProject(t)
	sizedLog(t, logs, "daemon.log", 100)
	rows := runRotationRegistry(t, mtixDir, nil)
	require.Len(t, rows, 1)
	require.Equal(t, service.DoctorPass, rows[0].Status)
	require.EqualValues(t, 6*10*1024*1024, rows[0].Data["limit_bytes"], "10 MiB x (5+1)")
}

func TestDoctorDaemonLogRotation_NonRegularFilesWarnAndAreNotFollowed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating Windows symlinks requires optional privileges")
	}
	mtixDir, logs, cfg := rotationDoctorProject(t)
	target := filepath.Join(t.TempDir(), "elsewhere.log")
	require.NoError(t, os.WriteFile(target, make([]byte, 1000), 0o600))
	require.NoError(t, os.Symlink(target, filepath.Join(logs, "daemon.log")))
	rows := runRotationRegistry(t, mtixDir, cfg)
	require.Len(t, rows, 1)
	require.Equal(t, service.DoctorWarn, rows[0].Status)
	require.Contains(t, rows[0].Detail, "not regular files, not counted: daemon.log")
	require.EqualValues(t, 0, rows[0].Data["total_bytes"])
}

// Through the stock command: text and --json, the exact fix, and --fix leaves logs alone.
func TestDoctorDaemonLogRotationCLI_OversizeAndFailureInTextAndJSON(t *testing.T) {
	root := doctorCLIBoard(t, "")
	logs := filepath.Join(root, ".mtix", "logs")
	require.NoError(t, os.MkdirAll(logs, 0o700))
	sizedLog(t, logs, "daemon.log", 10*1024*1024)
	for i := 1; i <= 5; i++ {
		sizedLog(t, logs, "daemon.log."+string(rune('0'+i)), 10*1024*1024)
	}
	sizedLog(t, logs, "daemon.log.6", 1) // 6 x 10 MiB + 1 byte: one over 10 MiB x (5+1) defaults... plus the live file
	require.NoError(t, os.WriteFile(filepath.Join(logs, daemonLogStateName),
		[]byte(`{"failed_at":"2026-11-29T10:20:30Z","error":"disk full"}`+"\n"), 0o600))

	for _, args := range [][]string{{"doctor"}, {"doctor", "--json"}, {"doctor", "--json", "--fix"}} {
		out := doctorCLIExecute(t, root, "", args...)
		require.Equal(t, 0, out.exit, out.stderr)
		require.Contains(t, out.stdout, "daemon.log.rotation")
		require.Contains(t, out.stdout, "disk full")
		require.Contains(t, out.stdout, "mtix config set daemon.log.max_size")
		if strings.Contains(strings.Join(args, " "), "--json") {
			var found map[string]string
			for _, row := range doctorCLIRows(t, out.stdout) {
				if row["id"] == "daemon.log.rotation" {
					found = row
				}
			}
			require.NotNil(t, found)
			require.Equal(t, "warn", found["status"])
			require.NotEmpty(t, found["fix"])
		} else {
			require.Contains(t, out.stdout, "[WARN] daemon.log.rotation")
		}
		require.True(t, logFileExists(logs, daemonLogStateName))
		require.True(t, logFileExists(logs, "daemon.log.6"))
	}
}
