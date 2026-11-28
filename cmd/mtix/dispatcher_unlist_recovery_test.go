// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/oplocal"
	"github.com/hyper-swe/mtix/internal/service"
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

// renderedStoreIdentityFixes runs the real mtix doctor renderer twice, as text
// and as --json, and returns the fix each prints for the store-identity row.
func renderedStoreIdentityFixes(t *testing.T, deps attachDoctorDeps) (text, jsonFix string) {
	t.Helper()
	svc := service.NewDoctorService(service.DoctorOptions{Platform: "linux"})
	require.NoError(t, registerAttachDoctorChecks(t.Context(), svc, deps))
	var textOut, jsonOut bytes.Buffer
	for _, run := range []struct {
		out  *bytes.Buffer
		json bool
	}{{&textOut, false}, {&jsonOut, true}} {
		if err := runDoctor(t.Context(), run.out, svc, doctorOutputOptions{JSON: run.json}); err != nil {
			require.ErrorIs(t, err, service.ErrDoctorChecksFailed)
		}
	}
	lines := strings.Split(textOut.String(), "\n")
	for i, line := range lines {
		if strings.Contains(line, "glue.store-identity") && i+1 < len(lines) {
			var found bool
			text, found = strings.CutPrefix(lines[i+1], "       fix: ")
			require.True(t, found, "the text renderer prints the fix under the row: %q", lines[i+1])
		}
	}
	var rows []service.DoctorResult
	require.NoError(t, json.Unmarshal(jsonOut.Bytes(), &rows))
	for _, row := range rows {
		if row.ID == "glue.store-identity" {
			jsonFix = row.Fix
		}
	}
	return text, jsonFix
}

// The recovery doctor prints for a recreated store is a command an operator
// copies into a host shell. For checkout paths holding a space, quotes, a
// dollar sign, a backtick, a backslash and a leading dash, run it through
// /bin/sh: sh must hand the CLI the exact checkout path, and the CLI must then
// remove that listing. The text and --json renderers are both run and must
// print the same fix.
func TestDoctorGlue_RecreatedStoreRecovery_PrintedCommandRunsThroughShell(t *testing.T) {
	for _, name := range []string{"agent's checkout", "dollar$HOME$(id)", "back`tick`", `back\slash`, "-dash", "mix $x `y` \\z 'q' -w"} {
		t.Run(name, func(t *testing.T) { checkRecoveryThroughShell(t, name) })
	}
}

func checkRecoveryThroughShell(t *testing.T, dir string) {
	t.Helper()
	saveAndResetApp(t)
	st := testutil.OperatorState(t)
	parent, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	root := filepath.Join(parent, dir)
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

	text, jsonFix := renderedStoreIdentityFixes(t, deps)
	require.NotEmpty(t, text, "the text renderer printed the identity fix")
	require.Equal(t, text, jsonFix, "--json prints the same recovery as text")
	require.Equal(t, row.Fix, text)

	_, afterRun, found := strings.Cut(text, "run mtix dispatcher")
	require.True(t, found, text)
	command, _, found := strings.Cut("mtix dispatcher"+afterRun, " from a host shell")
	require.True(t, found, text)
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
