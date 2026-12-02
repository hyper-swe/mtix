// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// Tests for MTIX-95.31.19.15 (policy R1, FR-7.8, FR-15.2i): the replace
// auto-import of a board that holds same-second legacy siblings under other
// uids. Two clones that upgraded from before uids were shared each assigned
// their own uids to the siblings of one decompose. When the board holds the
// siblings under the same ids and titles (SAME), or two of them swapped with
// one title (SWAP, equal titles), the import is not refused and each task
// whose uid it takes is named on one notice line.
package service_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// legacyAdoptionNotice is what each adopted task's notice line says.
const legacyAdoptionNotice = "took the board's uid in a same-second legacy adoption"

// newSiblingsFixture builds a project of five siblings created in one second
// (PROJ-1..PROJ-5), each holding a uid assigned at upgrade, with the titles
// of the two tasks in equalTitles set to one title.
func newSiblingsFixture(t *testing.T, equalTitles ...string) *guardFixture {
	t.Helper()
	ctx := context.Background()
	f := newGuardFixture(t)
	created := time.Date(2026, 9, 24, 8, 0, 0, 0, time.UTC)
	for i := 3; i <= 5; i++ {
		id := fmt.Sprintf("PROJ-%d", i)
		require.NoError(t, f.store.CreateNode(ctx, &model.Node{
			ID: id, Project: "PROJ", Depth: 0, Seq: i, Title: "Task " + id,
			Status: model.StatusOpen, Priority: model.PriorityMedium, Weight: 1.0,
			NodeType: model.NodeTypeEpic, ContentHash: "h-" + id, CreatedAt: created, UpdatedAt: created,
		}))
	}
	for _, id := range equalTitles {
		// The one title two swapped siblings hold on both clones.
		_, err := f.store.WriteDB().ExecContext(ctx, `UPDATE nodes SET title = ? WHERE id = ?`, "Write the tests", id)
		require.NoError(t, err)
	}
	for i := 1; i <= 5; i++ {
		setUpgradedUID(t, f, fmt.Sprintf("PROJ-%d", i))
	}
	return f
}

// adoptionLines returns the notice lines that name a same-second legacy
// adoption.
func adoptionLines(notices string) []string {
	var lines []string
	for _, line := range strings.Split(notices, "\n") {
		if strings.Contains(line, legacyAdoptionNotice) {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestAutoImport_SameSecondLegacyAdoption_NamesEachTaskWhoseUIDItTakes
// verifies a board that holds five same-second siblings under the same ids
// and titles but other uids (SAME), and one that swaps two of them under one
// title (SWAP with equal titles), are imported, not refused: no duplicate,
// the board's uids kept, and one notice line per task whose uid the import
// took, naming its id.
func TestAutoImport_SameSecondLegacyAdoption_NamesEachTaskWhoseUIDItTakes(t *testing.T) {
	tests := []struct {
		name        string
		equalTitles []string
		adopted     []string
	}{
		{"SAME, five siblings", nil, []string{"PROJ-1", "PROJ-2", "PROJ-3", "PROJ-4", "PROJ-5"}},
		{"SWAP with equal titles, two of five", []string{"PROJ-2", "PROJ-3"}, []string{"PROJ-2", "PROJ-3"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			f := newSiblingsFixture(t, tt.equalTitles...)
			want := make(map[string]string, len(tt.adopted))
			f.pull(t, f.teammateBoard(t, func(d *sqlite.ExportData) {
				for _, id := range tt.adopted {
					n := &d.Nodes[nodeIndex(t, d, id)]
					n.UID = uidMintedAt(t, upgradedAt().Add(time.Hour))
					want[id] = n.UID
				}
			}))

			require.NoError(t, f.svc.AutoImport(ctx, f.mtixDir), "notices: %s", f.notices.String())

			lines := adoptionLines(f.notices.String())
			require.Len(t, lines, len(tt.adopted), "one line per adopted task: %s", f.notices.String())
			for i, id := range tt.adopted {
				assert.Contains(t, lines[i], "mtix: "+id+" ")
				node, err := f.store.GetNode(ctx, id)
				require.NoError(t, err)
				assert.Equal(t, want[id], node.UID, "the board's uid is kept")
			}
			nodes, err := f.store.Export(ctx, "", "")
			require.NoError(t, err)
			assert.Len(t, nodes.Nodes, 5, "no duplicate")
		})
	}
}
