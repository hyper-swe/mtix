// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/oplocal"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/hyper-swe/mtix/internal/testutil"
)

// listedCheckoutAt lists a checkout at root (a real store under .mtix/data and
// a .git directory), like listedBoardCheckout but at a chosen path.
func listedCheckoutAt(t *testing.T, st *oplocal.State, root string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".git"), 0o755))
	dataDir := filepath.Join(root, ".mtix", "data")
	require.NoError(t, os.MkdirAll(dataDir, 0o755))
	store, err := sqlite.New(dataDir, slog.Default())
	require.NoError(t, err)
	id, err := store.StoreInstanceID(t.Context())
	require.NoError(t, err)
	require.NoError(t, store.Close())
	require.NoError(t, st.ListBoardInstance(t.Context(), oplocal.ListedBoard{Key: id, Path: root, StoreInstanceID: id}))
}

// The recovery doctor prints for a recreated store is a command an operator
// copies into a host shell. Run it through /bin/sh with a path holding a space
// and a single quote: sh must hand the CLI the exact checkout path, and the
// CLI must then remove that listing. The JSON row carries the same text.
func TestDoctorGlue_RecreatedStoreRecovery_PrintedCommandRunsThroughShell(t *testing.T) {
	saveAndResetApp(t)
	st := testutil.OperatorState(t)
	parent, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	root := filepath.Join(parent, "agent's checkout")
	listedCheckoutAt(t, st, root)
	t.Chdir(root)
	deps, err := productionAttachDoctorDeps(t.Context())
	require.NoError(t, err)

	data := filepath.Join(root, ".mtix", "data")
	require.NoError(t, os.Remove(filepath.Join(data, "mtix.db")))
	for _, side := range []string{"mtix.db-wal", "mtix.db-shm"} {
		require.NoError(t, removeIfPresent(filepath.Join(data, side)))
	}
	initStoreAt(t, root)
	row, ok := attachDoctorRows(t, deps, false)["glue.store-identity"]
	require.True(t, ok, "a recreated store has an identity row")

	raw, err := json.Marshal(row)
	require.NoError(t, err)
	var decoded struct {
		Fix string `json:"fix"`
	}
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, row.Fix, decoded.Fix, "--json prints the same recovery as text")

	_, afterRun, found := strings.Cut(row.Fix, "run mtix dispatcher")
	require.True(t, found, row.Fix)
	command, _, found := strings.Cut("mtix dispatcher"+afterRun, " from a host shell")
	require.True(t, found, row.Fix)
	out, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", `mtix() { printf '%s\000' "$@"; }; `+command).CombinedOutput()
	require.NoError(t, err, "%s", out)
	args := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	require.Equal(t, []string{"dispatcher", "unlist", "--yes", root}, args)

	rows, err := st.ListedBoards(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NoError(t, runUnlistTestCommand(t, args[2:]))
	rows, err = st.ListedBoards(t.Context())
	require.NoError(t, err)
	require.Empty(t, rows)
}
