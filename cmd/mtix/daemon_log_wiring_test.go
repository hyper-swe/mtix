// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/postgres/transport"
)

func rotatorHeld(r *daemonLogRotator) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.held
}

// runDaemon arms the own log once it holds the daemon lock and closes it on
// the way out (a cancelled context ends the loop after its first pass).
func TestRunDaemon_ArmsTheOwnLogAfterTheLockAndClosesIt(t *testing.T) {
	daemonLogProject(t)
	initAppForTest(t, findCommand(t, "daemon"), "info")
	rot := app.daemonLog
	require.NotNil(t, rot)
	require.True(t, rotatorHeld(rot), "the logger is held until the daemon owns its lock")

	ctx, cancel := context.WithCancel(testContext(t))
	cancel()
	var out, errOut bytes.Buffer
	require.NoError(t, runDaemon(ctx, &out, &errOut, nil, transport.Options{}, 1))

	require.False(t, rotatorHeld(rot), "runDaemon arms the logger after taking the lock")
	require.Nil(t, app.daemonLog, "runDaemon closes the own log on exit")
}

// daemonLogProject starts a project with the stock startup fixtures and
// returns it as the working directory, with the app context isolated.
func daemonLogProject(t *testing.T) string {
	t.Helper()
	saveAndResetApp(t)
	project := startupApprovalFixture(t, false)
	t.Chdir(project)
	return project
}

func findCommand(t *testing.T, args ...string) *cobra.Command {
	t.Helper()
	cmd, _, err := newRootCmd().Find(args)
	require.NoError(t, err)
	return cmd
}

func initAppForTest(t *testing.T, cmd *cobra.Command, level string) {
	t.Helper()
	require.NoError(t, initApp(cmd, level))
	t.Cleanup(func() {
		require.NoError(t, closeDaemonLogger())
		if app.store != nil {
			require.NoError(t, app.store.Close())
		}
	})
}

func TestIsDaemonRunCommand_OnlyTheForegroundLoop(t *testing.T) {
	tests := []struct {
		args []string
		want bool
	}{
		{[]string{"daemon"}, true},
		{[]string{"daemon", "install"}, false},
		{[]string{"daemon", "start"}, false},
		{[]string{"daemon", "stop"}, false},
		{[]string{"sync", "daemon"}, true}, // the deprecated alias shares the lock and the cap
		{[]string{"sync", "push"}, false},
		{[]string{"hooks", "list"}, false},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			require.Equal(t, tt.want, isDaemonRunCommand(findCommand(t, tt.args...)))
		})
	}
	require.False(t, isDaemonRunCommand(newRootCmd()))
}

// MTIX-259.2 story 1: the daemon's slog output lands in .mtix/logs/daemon.log.
func TestInstallDaemonLogger_DaemonCommandLogsToDaemonLog(t *testing.T) {
	project := daemonLogProject(t)
	initAppForTest(t, findCommand(t, "daemon"), "info")

	// Before the daemon holds its lifetime lock the logger only writes to stderr.
	early := captureStderr(t, func() { app.logger.Info("before_the_lock") })
	require.Contains(t, early, "msg=before_the_lock")
	require.False(t, logFileExists(filepath.Join(project, ".mtix", "logs"), "daemon.log"), "a process without the lock never creates the log")

	armDaemonLogger()
	app.logger.Info("daemon_log_marker", "k", "v")
	app.logger.Debug("below_the_level")

	path := filepath.Join(project, ".mtix", "logs", "daemon.log")
	body := readLogFile(t, filepath.Dir(path), "daemon.log")
	require.Contains(t, body, "msg=daemon_log_marker")
	require.NotContains(t, body, "below_the_level")
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
}

func TestInstallDaemonLogger_OtherCommandsDoNotCreateADaemonLog(t *testing.T) {
	project := daemonLogProject(t)
	initAppForTest(t, findCommand(t, "hooks", "list"), "debug")
	app.logger.Info("not the daemon")
	require.False(t, logFileExists(filepath.Join(project, ".mtix", "logs"), "daemon.log"))
	require.Nil(t, app.daemonLog)
}

// MTIX-259.2 story 1: a successful auto-export writes nothing at INFO by
// default; at debug the same export is in the daemon log, which proves the
// sync service itself logs through the daemon's rotator.
func TestInstallDaemonLogger_SuccessfulAutoExportWritesNothingAtInfo(t *testing.T) {
	for _, level := range []string{"info", "warn", "error"} {
		t.Run(level, func(t *testing.T) {
			project := daemonLogProject(t)
			initAppForTest(t, findCommand(t, "daemon"), level)
			armDaemonLogger()
			require.NoError(t, app.syncSvc.AutoExport(testContext(t), app.mtixDir))
			require.FileExists(t, filepath.Join(project, ".mtix", "tasks.json"))
			dir := filepath.Join(project, ".mtix", "logs")
			require.Zero(t, dirLogBytesIfPresent(t, dir), "a successful export must leave the daemon log empty at %s", level)
		})
	}
	t.Run("debug", func(t *testing.T) {
		project := daemonLogProject(t)
		initAppForTest(t, findCommand(t, "daemon"), "debug")
		armDaemonLogger()
		require.NoError(t, app.syncSvc.AutoExport(testContext(t), app.mtixDir))
		require.Contains(t, readLogFile(t, filepath.Join(project, ".mtix", "logs"), "daemon.log"), "msg=sync_export_completed")
	})
}

func dirLogBytesIfPresent(t *testing.T, dir string) int64 {
	t.Helper()
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return 0
	}
	return dirLogBytes(t, dir)
}

// The daemon log honours daemon.log.max_size and daemon.log.keep from config.
func TestInstallDaemonLogger_UsesConfiguredSizeAndKeep(t *testing.T) {
	project := daemonLogProject(t)
	cfg, err := service.NewConfigService(filepath.Join(project, ".mtix", "config.yaml"))
	require.NoError(t, err)
	_, err = cfg.Set("daemon.log.max_size", "64KiB")
	require.NoError(t, err)
	_, err = cfg.Set("daemon.log.keep", "1")
	require.NoError(t, err)

	installDaemonLogger(filepath.Join(project, ".mtix"), "info", cfg)
	t.Cleanup(func() { require.NoError(t, closeDaemonLogger()) })
	armDaemonLogger()
	for i := 0; i < 1500; i++ {
		app.logger.Info("fill", "i", i, "pad", strings.Repeat("p", 100))
	}
	dir := filepath.Join(project, ".mtix", "logs")
	require.LessOrEqual(t, dirLogBytes(t, dir), int64(2*64*1024), "max_size 64KiB x (keep 1 + 1)")
	require.True(t, logFileExists(dir, "daemon.log.1"))
	require.False(t, logFileExists(dir, "daemon.log.2"), "keep=1 leaves one rotated file")
}
