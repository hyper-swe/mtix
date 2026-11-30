// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-2.3.2.3.1: the staged dry run (DryRunStaged) agrees with the in-memory dry
// run (countImportChanges) on the checksum, on whether the import writes, and
// on the errors it raises, and counts exactly the rows of the cases whose
// in-memory count is the number of rows. Written red-first.
package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// dryRunEdit changes the export of the store before it is staged as the file.
type dryRunEdit func(d *ExportData)

// dryRunCase is one file the dry runs are given. exact is the in-memory count
// of a merge where it is the number of rows written (SQLite's total_changes
// also counts the search-index and roll-up rows of the other cases), or -1.
type dryRunCase struct {
	name  string
	edit  dryRunEdit
	exact int64
}

func dryRunCases() []dryRunCase {
	hist := func(id, uid, event string) exportHistoryEntry {
		e := stageHistoryEntry(id, uid, event)
		e.Kind, e.Origin = "change", "local"
		return e
	}
	return []dryRunCase{
		{"unchanged", func(*ExportData) {}, 0},
		{"title edited", func(d *ExportData) { d.Nodes[1].Title, d.Nodes[1].ContentHash = "new", "h2" }, -1},
		{"acceptance edited", func(d *ExportData) {
			d.Nodes[0].Acceptance, d.Nodes[0].ContentHash = "Done when it lists", "h-acc"
		}, 1},
		{"dependency added", func(d *ExportData) {
			d.Dependencies = append(d.Dependencies, exportDep{FromID: "LIV-1", ToID: "LIV-4", DepType: "blocks", CreatedAt: "2026-01-01T00:00:00Z"})
		}, 1},
		{"node added", func(d *ExportData) {
			n := stageNode("LIV-50", "fresh")
			n.Project, n.Seq = "LIV", 50
			d.Nodes = append(d.Nodes, n)
		}, -1},
		{"history entry added", func(d *ExportData) {
			d.Nodes[2].History = append(d.Nodes[2].History, hist("e-new", taskHistoryKey(&d.Nodes[2]), "ev-new"))
		}, 1},
		{"orphan history added", func(d *ExportData) { d.History = append(d.History, hist("o-new", "gone-new", "ev-onew")) }, 1},
		// An equal content hash with other columns: the merge keeps the local node.
		{"updated_at differs under an equal hash", func(d *ExportData) { d.Nodes[0].UpdatedAt = "2027-01-01T00:00:00Z" }, 0},
		{"progress differs under an equal hash", func(d *ExportData) { d.Nodes[1].Progress = 0.5 }, 0},
		{"creator differs under an equal hash", func(d *ExportData) { d.Nodes[1].Creator = "someone" }, 0},
		{"1.x file, columns differ under an equal hash", func(d *ExportData) {
			d.SchemaVersion = "1.0.0"
			d.Nodes[0].Metadata, d.Nodes[1].PreviousStatus = `{"k":"v"}`, "blocked"
		}, 0},
		{"1.x file, title edited", func(d *ExportData) {
			d.SchemaVersion = "1.0.0"
			d.Nodes[1].Title, d.Nodes[1].ContentHash = "new", "h2"
		}, -1},
		// Workflow values that differ: the merge settles them, and writes the choice.
		{"status differs under an equal hash", func(d *ExportData) { d.Nodes[0].Status = "done" }, -1},
		{"assignee differs under an equal hash", func(d *ExportData) { d.Nodes[0].Assignee = "bob" }, -1},
		{"annotation added under an equal hash", func(d *ExportData) {
			d.Nodes[0].Annotations = []model.Annotation{{ID: "a1", Author: "x", Text: "note", CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}}
		}, -1},
		{"uid adopted under an equal hash", func(d *ExportData) { d.Nodes[0].UID = "uid-adopted" }, -1},
	}
}

// DryRunStaged reads the checksum of the store and counts what the import would
// change, from the staged file and the store: the same checksum, and zero when
// and only when the in-memory dry run (countImportChanges) counts zero, for every
// file of the table and both modes; where the in-memory count is the number of
// rows written, the same count.
func TestDryRunStaged_ZeroExactlyWhenTheInMemoryCountIsZero(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []ImportMode{ImportModeMerge, ImportModeReplace} {
		for _, tc := range dryRunCases() {
			t.Run(string(mode)+" "+tc.name, func(t *testing.T) {
				s := liveStore(t, 4, true)
				data, err := s.Export(ctx, "", "")
				require.NoError(t, err)
				tc.edit(data)
				require.NoError(t, RecomputeExportChecksum(data))
				// Prefer ours: the file's workflow values lose, so the merge needs no choice.
				want, wantSum, err := s.countImportChanges(ctx, data, mode, localWrites{}, WorkflowResolution{Prefer: WorkflowOurs})
				require.NoError(t, err)
				got, err := s.DryRunStaged(ctx, stageDoc(t, data), mode, 0)
				require.NoError(t, err)
				assert.Equal(t, wantSum, got.StoreChecksum)
				assert.Equal(t, want == 0, got.Changes == 0, "in-memory count %d, staged count %d", want, got.Changes)
				if mode == ImportModeMerge && tc.exact >= 0 {
					assert.Equal(t, tc.exact, want, "the table's in-memory count")
					assert.Equal(t, tc.exact, got.Changes)
				}
			})
		}
	}
}

// A merge that finds the file's node under an equal content hash with other
// columns changes nothing: the common case of an older tasks.json merged back
// after the local task moved on is not counted as a change.
func TestDryRunStaged_AnOlderCopyOfALocalChangeCountsNothing(t *testing.T) {
	ctx := context.Background()
	s := liveStore(t, 4, true)
	data, err := s.Export(ctx, "", "")
	require.NoError(t, err)
	_, err = s.writeDB.ExecContext(ctx, `UPDATE nodes SET progress = 0.5, updated_at = '2027-02-02T00:00:00Z', creator = 'agent-1' WHERE id = 'LIV-1'`)
	require.NoError(t, err)
	want, _, err := s.countImportChanges(ctx, data, ImportModeMerge, localWrites{}, WorkflowResolution{})
	require.NoError(t, err)
	got, err := s.DryRunStaged(ctx, stageDoc(t, data), ImportModeMerge, 0)
	require.NoError(t, err)
	assert.Zero(t, want)
	assert.Zero(t, got.Changes)
}

// A replace deletes and writes every row, so it counts as a change whenever the
// store or the file holds rows; a merge of the empty file changes nothing.
func TestDryRunStaged_ReplaceDropsLiveOnlyRows(t *testing.T) {
	ctx := context.Background()
	s := liveStore(t, 3, false)
	empty := validFile(t, &ExportData{})
	for mode, wantZero := range map[ImportMode]bool{ImportModeMerge: true, ImportModeReplace: false} {
		want, _, err := s.countImportChanges(ctx, empty, mode, localWrites{}, WorkflowResolution{})
		require.NoError(t, err)
		got, err := s.DryRunStaged(ctx, stageDoc(t, empty), mode, 0)
		require.NoError(t, err)
		assert.Equal(t, wantZero, want == 0)
		assert.Equal(t, wantZero, got.Changes == 0, "mode %s", mode)
	}
}

// The local moves the plan made count as changes, so a file that only renumbers
// local tasks still takes its backup.
func TestDryRunStaged_PlannedLocalMovesCount(t *testing.T) {
	s := liveStore(t, 2, false)
	data, err := s.Export(context.Background(), "", "")
	require.NoError(t, err)
	got, err := s.DryRunStaged(context.Background(), stageDoc(t, data), ImportModeMerge, 3)
	require.NoError(t, err)
	assert.Equal(t, int64(3), got.Changes)
}

func inboxJournalOf(t *testing.T, payload string) *InboxJournal {
	t.Helper()
	j := &InboxJournal{Version: 1, Events: []inboxJournalEvent{{EventID: "01INBOXEVENT0000000000000A", Project: "LIV", NodeID: "LIV-1",
		Author: "a", Payload: payload, CreatedAt: "2026-01-01T00:00:00Z"}}}
	var err error
	j.Checksum, err = inboxJournalChecksum(j)
	require.NoError(t, err)
	return j
}

// An inbox event the store does not hold is a row the import would add.
func TestDryRunStaged_InboxEventsCount(t *testing.T) {
	s := liveStore(t, 2, false)
	data, err := s.Export(context.Background(), "", "")
	require.NoError(t, err)
	data.InboxJournal = inboxJournalOf(t, "{}")
	got, err := s.DryRunStaged(context.Background(), stageDoc(t, data), ImportModeMerge, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(1), got.Changes)
}

// ackedInboxJournalOf is a journal of one inbox event addressed to agent-x,
// acknowledged or not.
func ackedInboxJournalOf(t *testing.T, acked bool) *InboxJournal {
	t.Helper()
	payload, err := json.Marshal(model.CommentPayload{To: "agent-x"})
	require.NoError(t, err)
	j := inboxJournalOf(t, string(payload))
	j.Events[0].Acked = acked
	if acked {
		j.Events[0].AckedAt = "2026-01-02T00:00:00Z"
	}
	j.Checksum, err = inboxJournalChecksum(j)
	require.NoError(t, err)
	return j
}

// The import writes an agent_inbox_ack row for every acknowledged event of the
// journal (importInboxEvent), including an event the store already holds: the
// staged count is zero exactly when the in-memory import writes nothing, so an
// acknowledgment the store lacks is a change and one it holds is not, and a new
// acknowledged event is one change, not two (MTIX-2.3.2.3.1.2).
func TestDryRunStaged_AnAckedInboxEventCountsExactlyWhenTheAckRowIsMissing(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name      string
		stored    *InboxJournal // already restored into the store, or nil
		wantStage int64
		wantZero  bool
	}{
		{"event and ack row present", ackedInboxJournalOf(t, true), 0, true},
		{"event present, ack row missing", ackedInboxJournalOf(t, false), 1, false},
		{"event missing", nil, 1, false},
	}
	// Merge only: a replace counts every live row, so its count is never zero here.
	for _, mode := range []ImportMode{ImportModeMerge} {
		for _, tc := range cases {
			t.Run(string(mode)+" "+tc.name, func(t *testing.T) {
				s := liveStore(t, 2, false)
				if tc.stored != nil {
					require.NoError(t, s.WithTx(ctx, func(tx *sql.Tx) error {
						return importInboxJournal(ctx, tx, tc.stored)
					}))
				}
				data, err := s.Export(ctx, "", "")
				require.NoError(t, err)
				data.InboxJournal = ackedInboxJournalOf(t, true)
				require.NoError(t, RecomputeExportChecksum(data))
				want, _, err := s.countImportChanges(ctx, data, mode, localWrites{}, WorkflowResolution{})
				require.NoError(t, err)
				got, err := s.DryRunStaged(ctx, stageDoc(t, data), mode, 0)
				require.NoError(t, err)
				assert.Equal(t, tc.wantZero, want == 0, "in-memory count %d", want)
				assert.Equal(t, tc.wantZero, got.Changes == 0, "staged count %d", got.Changes)
				assert.Equal(t, tc.wantStage, got.Changes)
			})
		}
	}
}

// An inbox event the store holds with other content stops the import before it
// writes (checkInboxJournalCollisions): the staged dry run returns the error the
// in-memory dry run returns, for both modes, and not a count.
func TestDryRunStaged_ACollidingInboxJournalIsRefusedAsTheInMemoryRunRefusesIt(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []ImportMode{ImportModeMerge, ImportModeReplace} {
		t.Run(string(mode), func(t *testing.T) {
			s := liveStore(t, 2, false)
			require.NoError(t, s.WithTx(ctx, func(tx *sql.Tx) error {
				return importInboxJournal(ctx, tx, inboxJournalOf(t, `{"a":1}`))
			}))
			data, err := s.Export(ctx, "", "")
			require.NoError(t, err)
			data.InboxJournal = inboxJournalOf(t, `{"a":2}`)
			_, _, wantErr := s.countImportChanges(ctx, data, mode, localWrites{}, WorkflowResolution{})
			_, gotErr := s.DryRunStaged(ctx, stageDoc(t, data), mode, 0)
			require.ErrorIs(t, wantErr, model.ErrConflict)
			require.ErrorIs(t, gotErr, model.ErrConflict)
			assert.Equal(t, wantErr.Error(), gotErr.Error())
		})
	}
}

// A file that holds a different task under an id the store holds is refused by
// the merge (refuseDifferentTask); the staged dry run refuses it with the same
// error instead of counting.
func TestDryRunStaged_RefusesTheDifferentTaskTheMergeRefuses(t *testing.T) {
	ctx := context.Background()
	s := liveStore(t, 4, false)
	data, err := s.Export(ctx, "", "")
	require.NoError(t, err)
	for i := range data.Nodes {
		if data.Nodes[i].ID == "LIV-3" {
			data.Nodes[i].UID = "uid-of-another-task"
		}
	}
	require.NoError(t, RecomputeExportChecksum(data))
	_, _, wantErr := s.countImportChanges(ctx, data, ImportModeMerge, localWrites{}, WorkflowResolution{})
	_, gotErr := s.DryRunStaged(ctx, stageDoc(t, data), ImportModeMerge, 0)
	require.ErrorIs(t, wantErr, model.ErrConflict)
	require.ErrorIs(t, gotErr, model.ErrConflict)
	assert.Equal(t, wantErr.Error(), gotErr.Error())
}

// The dry run leaves the store as it found it.
func TestDryRunStaged_WritesNothing(t *testing.T) {
	ctx := context.Background()
	s := liveStore(t, 3, true)
	before := liveChecksum(t, s)
	data, err := s.Export(ctx, "", "")
	require.NoError(t, err)
	data.Nodes[0].Title = "changed"
	require.NoError(t, RecomputeExportChecksum(data))
	_, err = s.DryRunStaged(ctx, stageDoc(t, data), ImportModeReplace, 0)
	require.NoError(t, err)
	assert.Equal(t, before, liveChecksum(t, s))
	var title string
	require.NoError(t, s.readDB.QueryRowContext(ctx, `SELECT title FROM nodes WHERE id = 'LIV-1'`).Scan(&title))
	assert.Equal(t, "task 1", title)
}

// A nil staged export is refused like the other staged entry points.
func TestDryRunStaged_NilStagedExportIsRejected(t *testing.T) {
	s := newInternalTestStore(t)
	_, err := s.DryRunStaged(context.Background(), nil, ImportModeMerge, 0)
	require.ErrorIs(t, err, model.ErrInvalidInput)
}
