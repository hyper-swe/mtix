// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

// holdProjectSyncLock holds the exclusive sync lock of the test project the
// way another mtix process (a push, an import or an export) does.
func holdProjectSyncLock(t *testing.T, mtixDir string) {
	t.Helper()
	holder, err := os.OpenFile(filepath.Join(mtixDir, "data", "sync.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	require.NoError(t, err)
	require.NoError(t, syscall.Flock(int(holder.Fd()), syscall.LOCK_EX))
	t.Cleanup(func() { require.NoError(t, holder.Close()) })
}

// fastLockWaitService rebuilds the sync service with a retry clock that
// jumps ten seconds per read, so the bounded wait for a busy lock ends at
// once instead of sleeping.
func fastLockWaitService(t *testing.T) {
	t.Helper()
	now := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	app.syncSvc = newSyncService(time.Now, syncServiceOptions{retryClock: func() time.Time {
		now = now.Add(10 * time.Second)
		return now
	}})
}

// decodeJSONStream decodes every JSON document printed on stdout.
func decodeJSONStream(t *testing.T, out string) []map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader([]byte(out)))
	var docs []map[string]any
	for {
		var doc map[string]any
		err := dec.Decode(&doc)
		if err == io.EOF {
			return docs
		}
		require.NoError(t, err, "stdout must hold only JSON documents: %q", out)
		docs = append(docs, doc)
	}
}

// TestRunSync_FixWithBusySyncLock_ReportsNotWrittenAndFails pins MTIX-342:
// while another process holds the sync lock, --fix must not print a success
// line, must say tasks.json was not rewritten because the lock is busy and
// how to retry, must return an error (exit non-zero), and --json reports
// written=false.
func TestRunSync_FixWithBusySyncLock_ReportsNotWrittenAndFails(t *testing.T) {
	tests := []struct {
		name string
		json bool
	}{
		{name: "text", json: false},
		{name: "json", json: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			initTestApp(t)
			mtixDir := setupSyncedState(t)
			app.mtixDir = mtixDir
			app.jsonOutput = tt.json
			fastLockWaitService(t)
			require.NoError(t, runCreate("Node B", "", "", 3, "", "", "", "", ""))
			tasksPath := filepath.Join(mtixDir, "tasks.json")
			before, err := os.ReadFile(tasksPath)
			require.NoError(t, err)
			holdProjectSyncLock(t, mtixDir)

			cmd := &cobra.Command{}
			cmd.SetContext(testContext(t))
			var runErr error
			out := captureStdout(t, func() { runErr = runSync(cmd, true) })

			require.Error(t, runErr, "a skipped rewrite must exit non-zero")
			require.ErrorIs(t, runErr, service.ErrExportLockBusy)
			require.Contains(t, runErr.Error(), "tasks.json was not rewritten")
			require.Contains(t, runErr.Error(), "sync lock is busy")
			require.Contains(t, runErr.Error(), "mtix sync --fix")
			require.NotContains(t, out, "Sync fixed")
			require.NotContains(t, out, "Sentinels refreshed")
			after, err := os.ReadFile(tasksPath)
			require.NoError(t, err)
			require.Equal(t, string(before), string(after), "tasks.json must not change")
			if tt.json {
				docs := decodeJSONStream(t, out)
				require.NotEmpty(t, docs)
				last := docs[len(docs)-1]
				require.Equal(t, false, last["written"])
			}
		})
	}
}

// TestRunSync_FixWithoutContention_PrintsTheExistingSuccessLines pins that
// the uncontended output is unchanged and --json reports written=true.
func TestRunSync_FixWithoutContention_PrintsTheExistingSuccessLines(t *testing.T) {
	tests := []struct {
		name     string
		json     bool
		drift    bool
		wantLine string
	}{
		{name: "in sync", wantLine: "Sentinels refreshed: tasks.json re-exported from database.\n"},
		{name: "drift", drift: true, wantLine: "Sync fixed: tasks.json updated from database.\n"},
		{name: "json", json: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			initTestApp(t)
			mtixDir := setupSyncedState(t)
			app.mtixDir = mtixDir
			app.jsonOutput = tt.json
			if tt.drift {
				require.NoError(t, runCreate("Node B", "", "", 3, "", "", "", "", ""))
			}

			cmd := &cobra.Command{}
			cmd.SetContext(testContext(t))
			var runErr error
			out := captureStdout(t, func() { runErr = runSync(cmd, true) })

			require.NoError(t, runErr)
			if tt.json {
				docs := decodeJSONStream(t, out)
				require.NotEmpty(t, docs)
				require.Equal(t, true, docs[len(docs)-1]["written"])
				return
			}
			require.Contains(t, out, tt.wantLine)
		})
	}
}
