// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// Tests for MTIX-95.31.19.15 (FR-7.8, FR-15.2i): two clones that upgraded
// from before uids were shared each backfilled their own uids, so a batch of
// siblings created in one second (a decompose) holds the same ids under
// different uids on both clones. The merge adopts the file's uid for each
// (policy R1, founder decision Q11 of MTIX-95.31.19.8):
//   - SAME: both clones hold the batch under the same ids and titles: every
//     task is adopted, with a warning each, nothing is refused or duplicated;
//   - SWAP, titles differ: the clones numbered two of the siblings
//     differently, so adopting would overwrite one task with another: the
//     merge is refused without --confirm, naming both pairs and the fix;
//   - SWAP, titles equal: nothing in the node tells it from SAME: adopted,
//     with a warning.
//
// A lone retitled task, the only one of its parent and creation second whose
// title differs in the file, keeps today's adoption.
package sqlite_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// batchTask is one task of a same-second batch: its title, description and uid.
type batchTask struct{ title, desc, uid string }

// createBatch creates REC-1..REC-n, the tasks in order, in s, all at
// sameIDTime (the second a decompose created them in).
func createBatch(t *testing.T, s *sqlite.Store, tasks []batchTask) {
	t.Helper()
	for i, b := range tasks {
		require.NoError(t, s.CreateNode(context.Background(), &model.Node{
			ID: fmt.Sprintf("REC-%d", i+1), Project: "REC", Seq: i + 1, Title: b.title, Description: b.desc,
			Status: model.StatusOpen, Priority: model.PriorityMedium, Weight: 1.0,
			NodeType: model.NodeTypeForDepth(0), ContentHash: "h-" + b.title + "-" + b.desc,
			UID: b.uid, CreatedAt: sameIDTime, UpdatedAt: sameIDTime,
		}))
	}
}

// batchTitles are the titles of the five siblings of every batch.
var batchTitles = []string{"Task one", "Task two", "Task three", "Task four", "Task five"}

// sameBatch returns the five siblings two clones hold under the same ids,
// titles and content, each clone having backfilled its own uids.
func sameBatch(t *testing.T) (local, file []batchTask) {
	t.Helper()
	for _, title := range batchTitles {
		local = append(local, batchTask{title, "About " + title, backfilledUID(t)})
		file = append(file, batchTask{title, "About " + title, backfilledUID(t)})
	}
	return local, file
}

// swapBatch returns five siblings of which the clones numbered REC-2 and
// REC-3 differently: the other three carry one uid on both clones; the
// file's REC-2 is the local REC-3 and the file's REC-3 the local REC-2,
// each under the uid its clone backfilled. titles are the titles of those
// two tasks (local REC-2, local REC-3).
func swapBatch(t *testing.T, titles [2]string) (local, file []batchTask) {
	t.Helper()
	shared := func(i int) batchTask {
		return batchTask{batchTitles[i], "About " + batchTitles[i], taskUID(t)}
	}
	first, fourth, fifth := shared(0), shared(3), shared(4)
	two := batchTask{titles[0], "About local two", backfilledUID(t)}
	three := batchTask{titles[1], "About local three", backfilledUID(t)}
	fileTwo := batchTask{titles[1], "About local three", backfilledUID(t)}
	fileThree := batchTask{titles[0], "About local two", backfilledUID(t)}
	return []batchTask{first, two, three, fourth, fifth}, []batchTask{first, fileTwo, fileThree, fourth, fifth}
}

// batchStores returns a local store holding local and a function that
// returns the export of a teammate's store holding file.
func batchStores(t *testing.T, local, file []batchTask) (*sqlite.Store, func() *sqlite.ExportData) {
	t.Helper()
	mine, theirs := newTestStore(t), newTestStore(t)
	createBatch(t, mine, local)
	createBatch(t, theirs, file)
	return mine, func() *sqlite.ExportData { return exportOf(t, theirs) }
}

// titleAt returns the title and the description node id holds in s.
func titleAt(t *testing.T, s *sqlite.Store, id string) (title, desc string) {
	t.Helper()
	// The title and description the store holds at id.
	require.NoError(t, s.WriteDB().QueryRowContext(context.Background(),
		`SELECT title, COALESCE(description, '') FROM nodes WHERE id = ?`, id).Scan(&title, &desc))
	return title, desc
}

// nodeCount returns how many nodes s holds, soft-deleted ones included.
func nodeCount(t *testing.T, s *sqlite.Store) int {
	t.Helper()
	var n int
	// Every node, so a duplicate left by a renumber shows.
	require.NoError(t, s.WriteDB().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM nodes`).Scan(&n))
	return n
}

// TestImportMerge_SameSecondBatchSameIDsAndTitles_AdoptsEveryTaskWithAWarning
// verifies a merge of five same-second siblings that both clones hold under
// the same ids and titles adopts all five uids, with or without --confirm:
// five warnings, no renumbering, no duplicate, no refusal; the staged plan
// decides the same.
func TestImportMerge_SameSecondBatchSameIDsAndTitles_AdoptsEveryTaskWithAWarning(t *testing.T) {
	for _, confirm := range []bool{true, false} {
		t.Run(fmt.Sprintf("confirm=%v", confirm), func(t *testing.T) {
			local, file := sameBatch(t)
			store, export := batchStores(t, local, file)

			report, err := planMatchesReconcile(t, store, export,
				sqlite.ImportReconcileOptions{Mode: sqlite.ImportModeMerge, Confirm: confirm}, false)

			require.NoError(t, err)
			assert.Len(t, report.UIDAdoptions, 5, "one warning per adopted uid")
			assert.Empty(t, report.LocalRenumbers, "no task is renumbered")
			assert.Equal(t, 5, nodeCount(t, store), "no duplicate")
			for i, want := range file {
				var uid string
				// The uid the merge left at the id.
				require.NoError(t, store.WriteDB().QueryRowContext(context.Background(),
					`SELECT uid FROM nodes WHERE id = ?`, fmt.Sprintf("REC-%d", i+1)).Scan(&uid))
				assert.Equal(t, want.uid, uid)
			}
		})
	}
}

// TestDiffReplace_SameSecondBatchSameIDsAndTitles_IsNotLossy verifies the
// replace auto-import compares five same-second siblings the clones hold
// under the same ids and titles as five updated tasks, and loses nothing, so
// the guard does not refuse it.
func TestDiffReplace_SameSecondBatchSameIDsAndTitles_IsNotLossy(t *testing.T) {
	local, file := sameBatch(t)
	store, export := batchStores(t, local, file)

	diff, err := sqlite.DiffReplace(exportOf(t, store), export())

	require.NoError(t, err)
	assert.False(t, diff.Lossy(), "nothing local is lost: %+v", diff.Losses)
	assert.Len(t, diff.Updated, 5, "each task takes the file's uid")
	assert.Empty(t, diff.Removed)
	assert.Empty(t, diff.Added)
}

// TestImportMerge_SameSecondSwapWithConfirm_OverwritesAndWarnsForEachPair
// pins what a merge does once --confirm lets it adopt two swapped siblings
// whose titles differ (and what it did before the refusal existed): the
// local REC-2 and REC-3 take the other's title and content, with a warning
// for each; the three tasks both clones hold under one uid are untouched.
func TestImportMerge_SameSecondSwapWithConfirm_OverwritesAndWarnsForEachPair(t *testing.T) {
	local, file := swapBatch(t, [2]string{"Task two", "Task three"})
	store, export := batchStores(t, local, file)

	report, err := planMatchesReconcile(t, store, export,
		sqlite.ImportReconcileOptions{Mode: sqlite.ImportModeMerge, Confirm: true}, false)

	require.NoError(t, err)
	assert.Len(t, report.UIDAdoptions, 2, "one warning per swapped pair")
	assert.Equal(t, 5, nodeCount(t, store))
	title, desc := titleAt(t, store, "REC-2")
	assert.Equal(t, "Task three", title, "the file's task overwrote the local one")
	assert.Equal(t, "About local three", desc)
	title, desc = titleAt(t, store, "REC-3")
	assert.Equal(t, "Task two", title)
	assert.Equal(t, "About local two", desc)
}

// TestImportMerge_SameSecondSwapWithEqualTitles_AdoptsAndWarnsForEachPair
// verifies two swapped siblings with one title, as repeated decompose titles
// give, cannot be told from the same tasks: the merge adopts them without
// --confirm, overwriting each with the other's content, with a warning each.
func TestImportMerge_SameSecondSwapWithEqualTitles_AdoptsAndWarnsForEachPair(t *testing.T) {
	local, file := swapBatch(t, [2]string{"Write the tests", "Write the tests"})
	store, export := batchStores(t, local, file)

	report, err := planMatchesReconcile(t, store, export,
		sqlite.ImportReconcileOptions{Mode: sqlite.ImportModeMerge}, false)

	require.NoError(t, err)
	assert.Len(t, report.UIDAdoptions, 2, "one warning per swapped pair")
	assert.Empty(t, report.LocalRenumbers)
	assert.NotContains(t, report.String(), "may be a swapped numbering", "no pair is flagged")
	_, desc := titleAt(t, store, "REC-2")
	assert.Equal(t, "About local three", desc, "the file's task overwrote the local one")
	_, desc = titleAt(t, store, "REC-3")
	assert.Equal(t, "About local two", desc)
}

// TestImportMerge_SameSecondSwapWithDifferingTitles_RefusedNamingBothPairs
// verifies a merge of two swapped same-second siblings with different titles
// refuses without --confirm: ErrImportConfirmationRequired, both pairs named
// with both titles, the fix (copy the local task, then --confirm), the store
// untouched; the staged plan refuses with the same text.
func TestImportMerge_SameSecondSwapWithDifferingTitles_RefusedNamingBothPairs(t *testing.T) {
	local, file := swapBatch(t, [2]string{"Task two", "Task three"})
	store, export := batchStores(t, local, file)
	before := storeSnapshotJSON(t, store)

	report, err := planMatchesReconcile(t, store, export,
		sqlite.ImportReconcileOptions{Mode: sqlite.ImportModeMerge}, false)

	require.ErrorIs(t, err, sqlite.ErrImportConfirmationRequired)
	assert.Equal(t, before, storeSnapshotJSON(t, store), "nothing is overwritten")
	assert.False(t, report.Applied)
	for _, want := range []string{
		`REC-2 (local "Task two", file "Task three")`,
		`REC-3 (local "Task three", file "Task two")`,
		"created in the same second",
		"mtix create",
		"--confirm",
	} {
		assert.Contains(t, err.Error(), want)
	}
	assert.NotContains(t, err.Error(), "REC-1", "a pair with one title is not named")
	assert.NotContains(t, err.Error(), "REC-4")
	assert.Contains(t, report.String(), "may be a swapped numbering", "the report says which tasks")
}

// TestImportMerge_SameSecondLoneRetitle_KeepsTodaysAdoption verifies a task
// whose uid and title differ, but that is the only one of its creation
// second and parent whose title differs, is a retitle, not a swap: it is
// adopted without --confirm, as before the same-second rule, whether its
// siblings hold one uid on both clones or were adopted with their titles.
func TestImportMerge_SameSecondLoneRetitle_KeepsTodaysAdoption(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T) (local, file []batchTask)
		want  int // adoptions
	}{
		{"siblings hold one uid", func(t *testing.T) ([]batchTask, []batchTask) {
			local, file := swapBatch(t, [2]string{"Task two", "Task three"})
			file[2] = local[2] // only REC-2 differs
			return local, file
		}, 1},
		{"siblings adopted with their titles", func(t *testing.T) ([]batchTask, []batchTask) {
			local, file := sameBatch(t)
			file[1].title, file[1].desc = "Task two, renamed", "About Task two, renamed"
			return local, file
		}, 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			local, file := tt.setup(t)
			store, export := batchStores(t, local, file)

			report, err := planMatchesReconcile(t, store, export,
				sqlite.ImportReconcileOptions{Mode: sqlite.ImportModeMerge}, false)

			require.NoError(t, err)
			assert.Len(t, report.UIDAdoptions, tt.want)
			title, _ := titleAt(t, store, "REC-2")
			assert.Equal(t, file[1].title, title)
		})
	}
}
