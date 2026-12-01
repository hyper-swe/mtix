// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// createSameSecondPair creates TEST-1 and TEST-2 in s with the given titles,
// both created in one second and each under a backfill uid, as a clone that
// upgraded from before uids were shared holds a decompose's siblings
// (MTIX-95.31.19.15).
func createSameSecondPair(t *testing.T, s *sqlite.Store, titles [2]string) {
	t.Helper()
	created := time.Date(2026, 9, 24, 8, 0, 0, 0, time.UTC)
	for i, title := range titles {
		uid, err := model.NewBackfillUID()
		require.NoError(t, err)
		require.NoError(t, s.CreateNode(context.Background(), &model.Node{
			ID: fmt.Sprintf("TEST-%d", i+1), Project: "TEST", Depth: 0, Seq: i + 1, Title: title,
			Status: model.StatusOpen, Priority: model.PriorityMedium, Weight: 1.0,
			NodeType: model.NodeTypeEpic, ContentHash: "h-" + title, UID: uid,
			CreatedAt: created, UpdatedAt: created,
		}))
	}
}

// writeSwappedBoard writes the board of a clone that numbered the two
// same-second siblings the other way round, and returns its path.
func writeSwappedBoard(t *testing.T, titles [2]string) string {
	t.Helper()
	src, err := sqlite.New(filepath.Join(t.TempDir(), "src.db"), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = src.Close() })
	createSameSecondPair(t, src, [2]string{titles[1], titles[0]})
	data, err := src.Export(context.Background(), "TEST", "test")
	require.NoError(t, err)
	raw, err := json.MarshalIndent(data, "", "  ")
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "board.json")
	require.NoError(t, os.WriteFile(path, raw, 0o600))
	return path
}

// TestRunImport_SameSecondSwap_RefusedWithoutConfirmAdoptedWith verifies mtix
// import --mode merge of a board that numbers two same-second siblings the
// other way round refuses without --confirm, naming both pairs with both
// titles and the fix, writes nothing and takes no backup; with --confirm it
// adopts the file's tasks (MTIX-95.31.19.15, FR-7.8).
func TestRunImport_SameSecondSwap_RefusedWithoutConfirmAdoptedWith(t *testing.T) {
	initTestApp(t)
	titles := [2]string{"Write the parser", "Write the printer"}
	createSameSecondPair(t, app.store, titles)
	path := writeSwappedBoard(t, titles)

	err := runImport(path, importFlags{mode: "merge"})

	require.ErrorIs(t, err, sqlite.ErrImportConfirmationRequired)
	assert.Contains(t, err.Error(), `TEST-1 (local "Write the parser", file "Write the printer")`)
	assert.Contains(t, err.Error(), `TEST-2 (local "Write the printer", file "Write the parser")`)
	assert.Contains(t, err.Error(), "mtix create")
	assert.Contains(t, err.Error(), "--confirm")
	assert.Empty(t, preSyncBackups(t), "an import that writes nothing takes no backup")
	first, getErr := app.store.GetNode(t.Context(), "TEST-1")
	require.NoError(t, getErr)
	assert.Equal(t, "Write the parser", first.Title, "nothing is overwritten")

	require.NoError(t, runImport(path, importFlags{mode: "merge", confirm: true}))
	first, getErr = app.store.GetNode(t.Context(), "TEST-1")
	require.NoError(t, getErr)
	assert.Equal(t, "Write the printer", first.Title, "with --confirm the file's task is adopted")
}
