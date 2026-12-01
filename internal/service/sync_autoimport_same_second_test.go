// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// Tests for MTIX-95.31.19.15 (FR-15.2i, FR-7.8): the automatic import's
// refusal names the same-second condition. Two tasks created in the same
// second that the pulled board holds under each other's titles and under
// other uids (assigned at upgrade) may be two clones' different numbering of
// the siblings: the refusal says so for each, and its merge option says the
// merge asks for --confirm for them, after the local task is copied. A single
// retitled task keeps the wording it had.
package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// sameSecondTrait is what the refusal says of a task created in the same
// second as another task the file holds under another uid.
const sameSecondTrait = "; created in the same second as another task the file holds under another uid, " +
	"so the clones may have numbered these siblings differently"

// sameSecondMergeNote is the start of what the merge option says of PROJ-1
// and PROJ-2 when both are in such a batch.
const sameSecondMergeNote = "a task created in the same second as another task under another uid, here " +
	"PROJ-1, PROJ-2, is refused by the merge until you rerun it with --confirm"

// TestAutoImport_SameSecondSwapAtUpgrade_RefusalNamesTheSameSecondCondition
// verifies the refusal of a board that swaps the titles of two tasks created
// in the same second, held under other uids assigned at upgrade, names the
// condition on both lines and in the merge option, and changes nothing; a
// board that retitles only one of them gets no such wording.
func TestAutoImport_SameSecondSwapAtUpgrade_RefusalNamesTheSameSecondCondition(t *testing.T) {
	tests := []struct {
		name    string
		swap    bool
		want    []string
		notWant []string
	}{
		{"two tasks swapped", true, []string{
			`  PROJ-1: treated as the same task (uid assigned at upgrade) (local "Task PROJ-1", file "Task PROJ-2")` +
				sameSecondTrait,
			`  PROJ-2: treated as the same task (uid assigned at upgrade) (local "Task PROJ-2", file "Task PROJ-1")` +
				sameSecondTrait,
			sameSecondMergeNote,
			"mtix create with its title and description",
		}, nil},
		{"one task retitled", false, []string{upgradeMatchedLine + "\n"},
			[]string{"created in the same second as another task", "is refused by the merge until you rerun it"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			f := newGuardFixture(t)
			setUpgradedUID(t, f, "PROJ-1")
			setUpgradedUID(t, f, "PROJ-2")
			f.pull(t, f.teammateBoard(t, func(d *sqlite.ExportData) {
				first, second := &d.Nodes[nodeIndex(t, d, "PROJ-1")], &d.Nodes[nodeIndex(t, d, "PROJ-2")]
				second.UID, second.Title = uidMintedAt(t, upgradedAt().Add(time.Hour)), "Teammate's PROJ-2"
				if tt.swap {
					first.UID, first.Title = uidMintedAt(t, upgradedAt().Add(time.Hour)), "Task PROJ-2"
					second.Title = "Task PROJ-1"
				}
			}))
			before := f.storeSnapshot(t)

			require.ErrorIs(t, f.svc.AutoImport(ctx, f.mtixDir), service.ErrAutoImportRefused)

			assert.Equal(t, before, f.storeSnapshot(t), "a refusal changes nothing")
			msg := f.notices.String()
			for _, w := range tt.want {
				assert.Contains(t, msg, w)
			}
			for _, w := range tt.notWant {
				assert.NotContains(t, msg, w)
			}
		})
	}
}
