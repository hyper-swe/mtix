// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// openProjectStore must open the path exactly as sqlite.New did: an existing
// data directory resolves to its mtix.db, and a path that does not exist yet is
// created as given. The worktree enrolment seeds its fresh clone store at a
// data path that is not there yet (TestLostLocalValues_PlainDoneSkew_IsNotLost),
// and joining a filename onto it made the open fail with SQLITE_CANTOPEN.
func TestOpenProjectStore_PathSemanticsMatchSqliteNew(t *testing.T) {
	root := t.TempDir()
	mtixDir := filepath.Join(root, ".mtix")
	require.NoError(t, os.MkdirAll(mtixDir, 0o700))

	existing := filepath.Join(mtixDir, "data")
	require.NoError(t, os.MkdirAll(existing, 0o700))
	st, err := openProjectStore(existing, mtixDir, slog.Default())
	require.NoError(t, err)
	require.NoError(t, st.Close())
	require.FileExists(t, filepath.Join(existing, "mtix.db"))

	missing := filepath.Join(mtixDir, "fresh-data")
	st, err = openProjectStore(missing, mtixDir, slog.Default())
	require.NoError(t, err, "a data path that does not exist yet opens as given, like sqlite.New")
	require.NoError(t, st.Close())
	require.FileExists(t, missing)
}
