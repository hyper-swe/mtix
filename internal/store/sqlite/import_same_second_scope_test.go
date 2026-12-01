// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// Tests for MTIX-95.31.19.15 (FR-7.8, FR-15.2i): what counts as one
// same-second batch. A batch is the pairs of one project, parent and creation
// instant whose titles differ in the file; a retitle in another batch, or
// beside siblings that merely adopt, is not a swap. The replace comparison,
// the merge plan and the staged plan read the batch through one rule.
package sqlite_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// TestDiffReplace_LoneRetitleBesideSameSecondBatch_IsNotMarkedSameSecond
// verifies a task retitled in the file, beside four siblings the clones hold
// under the same titles and other uids, is marked SameTaskAtUpgrade but not
// SameSecond: the four adoptions do not count toward its batch, so it stays
// a retitle, as the merge plans treat it; the four are named as adopted.
func TestDiffReplace_LoneRetitleBesideSameSecondBatch_IsNotMarkedSameSecond(t *testing.T) {
	local, file := sameBatch(t)
	file[1].title, file[1].desc = "Task two, renamed", "About Task two, renamed"
	store, export := batchStores(t, local, file)

	diff, err := sqlite.DiffReplace(exportOf(t, store), export())

	require.NoError(t, err)
	require.Len(t, diff.Losses, 1, "only the retitled task is a loss: %+v", diff.Losses)
	loss := diff.Losses[0]
	assert.Equal(t, "REC-2", loss.NodeID)
	assert.True(t, loss.SameTaskAtUpgrade)
	assert.False(t, loss.SameSecond, "a lone retitle is not a possible swap")
	assert.Equal(t, []string{"REC-1", "REC-3", "REC-4", "REC-5"}, diff.SameSecondAdopted)
}

// TestImportMerge_RetitledTaskUnderEachOfTwoParents_AdoptsWithoutConfirm
// verifies one retitled child under each of two parents, all created in one
// second, are two retitles, not a swap: the parent is part of the batch, so
// each child is alone in its batch and the merge adopts both without
// --confirm, the staged plan agreeing.
func TestImportMerge_RetitledTaskUnderEachOfTwoParents_AdoptsWithoutConfirm(t *testing.T) {
	mine, theirs := newTestStore(t), newTestStore(t)
	roots := [2]string{taskUID(t), taskUID(t)}
	for _, s := range []*sqlite.Store{mine, theirs} {
		createSameIDTask(t, s, "REC-1", "", 1, roots[0], "Parent one")
		createSameIDTask(t, s, "REC-2", "", 2, roots[1], "Parent two")
	}
	createSameIDTask(t, mine, "REC-1.1", "REC-1", 1, backfilledUID(t), "Child of one")
	createSameIDTask(t, mine, "REC-2.1", "REC-2", 1, backfilledUID(t), "Child of two")
	createSameIDTask(t, theirs, "REC-1.1", "REC-1", 1, backfilledUID(t), "Child of one, renamed")
	createSameIDTask(t, theirs, "REC-2.1", "REC-2", 1, backfilledUID(t), "Child of two, renamed")

	report, err := planMatchesReconcile(t, mine, func() *sqlite.ExportData { return exportOf(t, theirs) },
		sqlite.ImportReconcileOptions{Mode: sqlite.ImportModeMerge}, false)

	require.NoError(t, err)
	assert.Len(t, report.UIDAdoptions, 2)
	assert.NotContains(t, report.String(), "may be a swapped numbering")
	title, _ := titleAt(t, mine, "REC-1.1")
	assert.Equal(t, "Child of one, renamed", title)
}

// TestImportMerge_RenumberAndSameSecondSwap_RefusalNamesBoth verifies a merge
// that both renumbers a local task and holds two swapped same-second siblings
// with different titles is refused naming both, so one --confirm is never
// given for a swap the refusal did not name; the staged plan says the same.
func TestImportMerge_RenumberAndSameSecondSwap_RefusalNamesBoth(t *testing.T) {
	local, file := swapBatch(t, [2]string{"Task two", "Task three"})
	mine, theirs := newTestStore(t), newTestStore(t)
	createBatch(t, mine, local)
	createBatch(t, theirs, file)
	createSameIDTask(t, mine, "REC-6", "", 6, taskUID(t), "Mine, sixth")
	createSameIDTask(t, theirs, "REC-6", "", 6, taskUID(t), "Theirs, sixth")
	before := storeSnapshotJSON(t, mine)

	report, err := planMatchesReconcile(t, mine, func() *sqlite.ExportData { return exportOf(t, theirs) },
		sqlite.ImportReconcileOptions{Mode: sqlite.ImportModeMerge}, false)

	require.ErrorIs(t, err, sqlite.ErrImportConfirmationRequired)
	assert.Equal(t, before, storeSnapshotJSON(t, mine), "nothing is overwritten")
	assert.False(t, report.Applied)
	for _, want := range []string{
		"1 local node(s) would be renumbered",
		`REC-2 (local "Task two", file "Task three")`,
		`REC-3 (local "Task three", file "Task two")`,
		"--confirm",
	} {
		assert.Contains(t, err.Error(), want)
	}
}
