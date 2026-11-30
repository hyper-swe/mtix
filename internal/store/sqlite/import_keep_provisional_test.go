// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-289.1.1 (ADR-003 Addendum C): a task the relay carries keeps its id. An
// import into a relay-attached store, and a relay bootstrap snapshot, renumber
// no incoming provisional node; the staged (dry-run) plan decides the same;
// hub-only and standalone imports settle provisional ids as before.
package sqlite_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// keepFixture is a store holding REC-1 and a clean child REC-1.1, and a file
// that holds one provisional child of REC-1 (as a relay peer minted it).
func keepFixture(t *testing.T) (*sqlite.Store, func() *sqlite.ExportData, string, string) {
	t.Helper()
	s := newTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, s.CreateNode(ctx, makeRootNode("REC-1", "REC", "Root", now)))
	require.NoError(t, s.CreateNode(ctx, makeChildNode("REC-1.1", "REC-1", "REC", "Clean child", 1, 1, now)))
	provUID := newUID(t)
	provID := provisionalPath(t, "REC-1", provUID)
	file := func() *sqlite.ExportData {
		return reconcileExport(t, "REC", sqlite.TestExportNode{
			ID: provID, ParentID: "REC-1", Project: "REC", Depth: 1, Seq: 0,
			Title: "Relay child", ContentHash: "p1", UID: provUID, CreatedAt: now, UpdatedAt: now,
		})
	}
	return s, file, provID, provUID
}

// TestImportReconcile_KeepProvisional_KeepsTheRelayID: with KeepProvisional the
// incoming provisional id is the id the store holds afterwards, no remap is
// recorded and no clean number is minted. Without it the node is renumbered.
func TestImportReconcile_KeepProvisional_KeepsTheRelayID(t *testing.T) {
	for _, keep := range []bool{true, false} {
		name := "relay_off"
		if keep {
			name = "relay_on"
		}
		t.Run(name, func(t *testing.T) {
			s, file, provID, provUID := keepFixture(t)
			report, _, err := s.ImportReconcile(context.Background(), file(), sqlite.ImportReconcileOptions{
				Mode: sqlite.ImportModeMerge, Confirm: true, KeepProvisional: keep})
			require.NoError(t, err)
			got, err := s.ResolveDisplayPathByUID(context.Background(), provUID)
			require.NoError(t, err)
			if keep {
				assert.Equal(t, provID, got, "a relay-carried task keeps its id")
				assert.Empty(t, report.Remaps)
				assert.True(t, model.IsProvisional(got))
				return
			}
			assert.Equal(t, "REC-1.2", got, "hub-only and standalone imports settle as before")
			assert.Len(t, report.Remaps, 1)
		})
	}
}

// TestImportReconcile_KeepProvisional_SubtreeKeepsEveryID: a provisional parent
// and its provisional child both keep their ids.
func TestImportReconcile_KeepProvisional_SubtreeKeepsEveryID(t *testing.T) {
	s := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, s.CreateNode(context.Background(), makeRootNode("REC-1", "REC", "Root", now)))
	parentUID, childUID := newUID(t), newUID(t)
	parentID := provisionalPath(t, "REC-1", parentUID)
	childID := provisionalPath(t, parentID, childUID)
	data := reconcileExport(t, "REC",
		sqlite.TestExportNode{ID: parentID, ParentID: "REC-1", Project: "REC", Depth: 1, Title: "P",
			ContentHash: "p", UID: parentUID, CreatedAt: now, UpdatedAt: now},
		sqlite.TestExportNode{ID: childID, ParentID: parentID, Project: "REC", Depth: 2, Title: "C",
			ContentHash: "c", UID: childUID, CreatedAt: now, UpdatedAt: now})
	report, _, err := s.ImportReconcile(context.Background(), data, sqlite.ImportReconcileOptions{
		Mode: sqlite.ImportModeMerge, Confirm: true, KeepProvisional: true})
	require.NoError(t, err)
	assert.Empty(t, report.Remaps)
	for uid, want := range map[string]string{parentUID: parentID, childUID: childID} {
		got, err := s.ResolveDisplayPathByUID(context.Background(), uid)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
}

// TestImportReconcile_KeepProvisional_HeldByOtherTask_IsRefused: an incoming
// provisional id that a DIFFERENT local task holds rejects the import with
// ErrConflict, as a clean id held by another task does; neither task is
// renumbered or overwritten. (Without KeepProvisional the node is renumbered.)
func TestImportReconcile_KeepProvisional_HeldByOtherTask_IsRefused(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, s.CreateNode(ctx, makeRootNode("REC-1", "REC", "Root", now)))
	local := provisionalChild(t, s, "REC-1", "REC", "Local task", 1)
	data := reconcileExport(t, "REC", sqlite.TestExportNode{
		ID: local.ID, ParentID: "REC-1", Project: "REC", Depth: 1, Title: "Other task",
		ContentHash: "o", UID: newUID(t), CreatedAt: now, UpdatedAt: now})

	report, _, err := s.ImportReconcile(ctx, data, sqlite.ImportReconcileOptions{
		Mode: sqlite.ImportModeMerge, Confirm: true, KeepProvisional: true})
	require.ErrorIs(t, err, model.ErrConflict)
	require.Len(t, report.Conflicts, 1)
	assert.Equal(t, local.ID, report.Conflicts[0].ImportPath)
	assert.False(t, report.Applied)
	got, err := s.ResolveDisplayPathByUID(ctx, local.UID)
	require.NoError(t, err)
	assert.Equal(t, local.ID, got, "the local task keeps its id")
	again, err := s.GetNode(ctx, local.ID)
	require.NoError(t, err)
	assert.Equal(t, "Local task", again.Title, "the local task is not overwritten")
}

// TestImportReconcile_KeepProvisional_SameTaskAgain_IsIdempotent: the same
// provisional task (same uid, same id) imported again is a no-op, not a conflict.
func TestImportReconcile_KeepProvisional_SameTaskAgain_IsIdempotent(t *testing.T) {
	s, file, provID, provUID := keepFixture(t)
	opts := sqlite.ImportReconcileOptions{Mode: sqlite.ImportModeMerge, Confirm: true, KeepProvisional: true}
	_, _, err := s.ImportReconcile(context.Background(), file(), opts)
	require.NoError(t, err)
	report, _, err := s.ImportReconcile(context.Background(), file(), opts)
	require.NoError(t, err)
	assert.Empty(t, report.Conflicts)
	got, err := s.ResolveDisplayPathByUID(context.Background(), provUID)
	require.NoError(t, err)
	assert.Equal(t, provID, got)
}

// TestPlanImportStaged_KeepProvisional_PlansNoRemap: the dry-run plan makes the
// decision ImportReconcile makes, with and without the option: the same report
// and remap, no remap with it, and a conflict (the same one) for a held id.
func TestPlanImportStaged_KeepProvisional_PlansNoRemap(t *testing.T) {
	for _, keep := range []bool{true, false} {
		s, file, _, _ := keepFixture(t)
		opts := sqlite.ImportReconcileOptions{Mode: sqlite.ImportModeMerge, Confirm: true, KeepProvisional: keep}
		report, err := planMatchesReconcile(t, s, file, opts, false)
		require.NoError(t, err)
		assert.Equal(t, !keep, len(report.Remaps) > 0, "keep=%v", keep)
	}

	s := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, s.CreateNode(context.Background(), makeRootNode("REC-1", "REC", "Root", now)))
	local := provisionalChild(t, s, "REC-1", "REC", "Local task", 1)
	held := func() *sqlite.ExportData {
		return reconcileExport(t, "REC", sqlite.TestExportNode{
			ID: local.ID, ParentID: "REC-1", Project: "REC", Depth: 1, Title: "Other task",
			ContentHash: "o", UID: "0192f2e0-7a3b-7000-8000-000000000001", CreatedAt: now, UpdatedAt: now})
	}
	_, err := planMatchesReconcile(t, s, held,
		sqlite.ImportReconcileOptions{Mode: sqlite.ImportModeMerge, Confirm: true, KeepProvisional: true}, false)
	require.ErrorIs(t, err, model.ErrConflict)
}
