// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/testutil/hostguard"
)

// Both ways a decision index is behind: a pending rebuild, and a journal row
// past the watermark that nothing indexed.
const (
	makeRebuildPending = `UPDATE decision_index_meta SET projector_version=1;`
	makeJournalGap     = `CREATE TEMP TABLE gap AS SELECT * FROM sync_events LIMIT 1;
		UPDATE temp.gap SET event_id='00000000-04d3-7000-8000-000000000000';
		INSERT INTO sync_events SELECT * FROM temp.gap;`
)

// mtix doctor and mtix sync doctor leave every byte of the database as it is
// and write nothing to its log, also with a configured author and a decision
// index that is behind. Both report it and name the repair.
//
// Limit: the board holds no dead agent registration. mtix sync doctor deletes
// one, that is a write, and that write may repair the decision index too. This
// test does not cover that case.
func TestDoctorCommands_StaleIndexAndConfiguredAuthor_KeepEveryByte(t *testing.T) {
	doctor := []string{"mtix decisions reindex"}
	// No hub is configured, so sync doctor fails its hub check.
	syncDoctor := []string{"PG reachable", "decisions.index", "mtix decisions reindex"}
	cases := []struct {
		name, args, makeStale string
		exits                 []int
		reports               []string
	}{
		{"doctor rebuild", "doctor", makeRebuildPending, []int{0, 1}, doctor},
		{"doctor gap", "doctor", makeJournalGap, []int{0, 1}, doctor},
		{"sync doctor rebuild", "sync doctor", makeRebuildPending, []int{2}, syncDoctor},
		{"sync doctor gap", "sync doctor", makeJournalGap, []int{2}, syncDoctor},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, path := boardWithStaleIndex(t, tc.makeStale)
			before, err := os.ReadFile(path)
			require.NoError(t, err)

			out, code := runMtixChild(t, dir, tc.args)

			require.Contains(t, tc.exits, code, out)
			for _, want := range tc.reports {
				require.Contains(t, out, want)
			}
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, sha256.Sum256(before), sha256.Sum256(after), out)
			require.Zero(t, walSize(t, path), "nothing was written to the log: %s", out)
		})
	}
}

// boardWithStaleIndex makes a board with a configured author, makes its
// decision index stale and returns the project and database paths, with the
// write-ahead log emptied.
func boardWithStaleIndex(t *testing.T, makeStale string) (dir, path string) {
	t.Helper()
	dir = t.TempDir()
	for _, setup := range [][]string{
		{"init", "--prefix", "TEST"},
		{"config", "set", "author_id", "reader"},
		{"config", "set", "sync.auto_sync", "false"},
		{"create", "A task"},
	} {
		_, err := runMtixIn(t, dir, setup...)
		require.NoError(t, err, "%v", setup)
	}
	require.NoError(t, closeApp())
	path = filepath.Join(dir, ".mtix", "data", "mtix.db")
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	// Another author than the configured one, so a persist would show.
	_, err = db.ExecContext(t.Context(), `UPDATE meta SET value='other' WHERE key='meta.sync.author_id';`+
		makeStale+`PRAGMA wal_checkpoint(TRUNCATE)`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	require.Zero(t, walSize(t, path), "the fixture starts with an empty log")
	return dir, path
}

// runMtixChild runs the command in a child process, because mtix sync doctor
// ends its process on a failed check.
func runMtixChild(t *testing.T, dir, args string) (output string, exitCode int) {
	t.Helper()
	child := exec.Command(os.Args[0], "-test.run=^TestHelperProcessMtixCLI$") //nolint:gosec // re-executes this test binary
	child.Dir = dir
	for _, kv := range hostguard.Environ() {
		if !strings.HasPrefix(kv, "MTIX_SYNC_") && !strings.HasPrefix(kv, "MTIX_AUTHOR_ID=") &&
			!strings.HasPrefix(kv, "MTIX_TEST_HELPER_ARGV=") {
			child.Env = append(child.Env, kv)
		}
	}
	child.Env = append(child.Env, "MTIX_TEST_HELPER_PROCESS=1", "MTIX_TEST_HELPER_ARGS="+args)
	var out bytes.Buffer
	child.Stdout, child.Stderr = &out, &out
	runErr := child.Run()
	var exit *exec.ExitError
	if runErr != nil {
		require.True(t, errors.As(runErr, &exit), "%v", runErr)
	}
	return out.String(), child.ProcessState.ExitCode()
}

// walSize is the size of the database's write-ahead log, 0 when there is none.
func walSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path + "-wal")
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}
	require.NoError(t, err)
	return info.Size()
}
