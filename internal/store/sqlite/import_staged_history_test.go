// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-2.3.2.3.1: the staged dry run counts a history entry only where the
// in-memory union stores it (historyUnion.add and uniqueEntries), so its count
// is zero exactly when the in-memory import changes nothing, and counts each
// stored entry once; a replace counts a row both the store and the file hold
// once. Written red-first.
package sqlite

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// The times are in the fixed-width form task_history stores (historyTimeLayout):
	// a retention marker's cutoff must be, and the entries then are valid exports.
	histEarlier = "2026-02-01T00:00:00.000000000Z" // before the retention cutoff the cases record
	histCutoff  = "2026-06-01T00:00:00.000000000Z"
	histLater   = "2026-07-01T00:00:00.000000000Z" // after the cutoff, long before the clock
	histFuture  = "2099-01-01T00:00:00.000000000Z" // past the clock-skew limit
)

// historyCase is one file, differing from the store in history alone. want is the
// number of entries the in-memory union stores (the in-memory count is one row each).
type historyCase struct {
	name  string
	setup func(t *testing.T, s *Store)
	edit  dryRunEdit
	want  int64
}

func changeEntry(id, uid, event, ts string) exportHistoryEntry {
	e := stageHistoryEntry(id, uid, event)
	e.Kind, e.Origin, e.TS = "change", "local", ts
	return e
}

func markerEntry(id, uid string, old, count string) exportHistoryEntry {
	e := changeEntry(id, uid, "ev-"+id, histEarlier)
	e.Kind, e.Field, e.Old, e.New = "retention_drop", "retention", &old, &count
	return e
}

// onNode adds entries to the history of the file's i-th node.
func onNode(i int, es ...exportHistoryEntry) dryRunEdit {
	return func(d *ExportData) { d.Nodes[i].History = append(d.Nodes[i].History, es...) }
}

// keyOf returns the history key of the i-th node of the file.
func keyOf(d *ExportData, i int) string { return taskHistoryKey(&d.Nodes[i]) }

// withCutoff records that the store trimmed the history of the node nodeID up to
// cutoff, under the node's history key (its uid, else its id: taskHistoryKey).
func withCutoff(t *testing.T, s *Store, nodeID, cutoff string) {
	t.Helper()
	var uid string
	require.NoError(t, s.readDB.QueryRowContext(context.Background(),
		`SELECT COALESCE(uid, '') FROM nodes WHERE id = ?`, nodeID).Scan(&uid))
	key := uid
	if key == "" {
		key = nodeID
	}
	_, err := s.writeDB.ExecContext(context.Background(),
		`INSERT INTO history_retention_cutoff (task_uid, cutoff_ts, updated_at) VALUES (?, ?, ?)`, key, cutoff, cutoff)
	require.NoError(t, err)
}

func historyCases() []historyCase {
	node0 := func(d *ExportData, es ...exportHistoryEntry) { onNode(0, es...)(d) }
	return []historyCase{
		{name: "a new entry", want: 1, edit: func(d *ExportData) {
			node0(d, changeEntry("n1", keyOf(d, 0), "ev-n1", histLater))
		}},
		{name: "identical copies of one entry", want: 1, edit: func(d *ExportData) {
			e := changeEntry("n1", keyOf(d, 0), "ev-n1", histLater)
			node0(d, e, e)
		}},
		{name: "one event under two ids, same content", want: 1, edit: func(d *ExportData) {
			node0(d, changeEntry("n1", keyOf(d, 0), "ev-x", histLater), changeEntry("n2", keyOf(d, 0), "ev-x", histLater))
		}},
		{name: "one event under three ids, same content", want: 1, edit: func(d *ExportData) {
			k := keyOf(d, 0)
			node0(d, changeEntry("n3", k, "ev-x", histLater), changeEntry("n1", k, "ev-x", histLater), changeEntry("n2", k, "ev-x", histLater))
		}},
		{name: "dated past the clock-skew limit", want: 0, edit: func(d *ExportData) {
			node0(d, changeEntry("n1", keyOf(d, 0), "ev-n1", histFuture))
		}},
		{name: "dated past the limit beside a stored entry", want: 1, edit: func(d *ExportData) {
			k := keyOf(d, 0)
			node0(d, changeEntry("n1", k, "ev-n1", histFuture), changeEntry("n2", k, "ev-n2", histLater))
		}},
		{name: "trimmed by a retention cutoff", want: 0,
			setup: func(t *testing.T, s *Store) { withCutoff(t, s, "LIV-1", histCutoff) },
			edit:  func(d *ExportData) { node0(d, changeEntry("n1", keyOf(d, 0), "ev-n1", histEarlier)) }},
		{name: "after the retention cutoff", want: 1,
			setup: func(t *testing.T, s *Store) { withCutoff(t, s, "LIV-1", histCutoff) },
			edit:  func(d *ExportData) { node0(d, changeEntry("n1", keyOf(d, 0), "ev-n1", histLater)) }},
		{name: "trimmed by a cutoff recorded ahead of the clock", want: 0,
			setup: func(t *testing.T, s *Store) { withCutoff(t, s, "LIV-1", histFuture) },
			edit:  func(d *ExportData) { node0(d, changeEntry("n1", keyOf(d, 0), "ev-n1", histEarlier)) }},
		{name: "a retention marker is not trimmed by the cutoff", want: 1,
			setup: func(t *testing.T, s *Store) { withCutoff(t, s, "LIV-1", histCutoff) },
			edit: func(d *ExportData) {
				node0(d, markerEntry("m1", keyOf(d, 0), histEarlier, "3"))
			}},
		{name: "a malformed retention marker", want: 0, edit: func(d *ExportData) {
			node0(d, markerEntry("m1", keyOf(d, 0), "not a time", "3"))
		}},
		{name: "a retention marker with a bad count", want: 0, edit: func(d *ExportData) {
			node0(d, markerEntry("m1", keyOf(d, 0), histEarlier, "0"))
		}},
		{name: "a legacy dot key at the top level", want: 0, edit: func(d *ExportData) {
			d.History = append(d.History, changeEntry("l1", "OLD-9", "ev-l1", histLater))
		}},
		{name: "an event key the store holds under another id", want: 0, edit: func(d *ExportData) {
			// The file lacks e-1-a, which the store holds under this event.
			d.Nodes[0].History = []exportHistoryEntry{changeEntry("n1", keyOf(d, 0), "ev-e-1-a", histLater)}
		}},
		{name: "an id the store holds with other content", want: 0, edit: func(d *ExportData) {
			d.Nodes[0].History[0].Actor = "someone-else"
		}},
		{name: "an id the file repeats with other content", want: 0, edit: func(d *ExportData) {
			k := keyOf(d, 0)
			a, b := changeEntry("n1", k, "ev-n1", histLater), changeEntry("n1", k, "ev-n1", histLater)
			b.Actor = "someone-else"
			node0(d, a, b)
		}},
		{name: "an id repeated on a node and at the top level", want: 0, edit: func(d *ExportData) {
			a, b := changeEntry("n1", keyOf(d, 0), "ev-n1", histLater), changeEntry("n1", "gone-new", "ev-n1", histLater)
			node0(d, a)
			d.History = append(d.History, b)
		}},
		{name: "one event under two ids, other content", want: 0, edit: func(d *ExportData) {
			k := keyOf(d, 0)
			a, b := changeEntry("n1", k, "ev-x", histLater), changeEntry("n2", k, "ev-x", histLater)
			b.Actor = "someone-else"
			node0(d, a, b)
		}},
		{name: "one event under three ids, one with other content", want: 0, edit: func(d *ExportData) {
			k := keyOf(d, 0)
			a, b, c := changeEntry("n1", k, "ev-x", histLater), changeEntry("n2", k, "ev-x", histLater), changeEntry("n3", k, "ev-x", histLater)
			c.Old = &c.Actor
			node0(d, a, b, c)
		}},
	}
}

// For every file that differs from the store in history alone, the staged dry run
// and the in-memory dry run agree on the checksum and both count what the union
// stores: zero where it skips every entry, one for each entry it stores.
func TestDryRunStaged_HistoryTheUnionSkipsCountsNothing(t *testing.T) {
	ctx := context.Background()
	for _, tc := range historyCases() {
		t.Run(tc.name, func(t *testing.T) {
			s := liveStore(t, 4, true)
			if tc.setup != nil {
				tc.setup(t, s)
			}
			data, err := s.Export(ctx, "", "")
			require.NoError(t, err)
			tc.edit(data)
			require.NoError(t, RecomputeExportChecksum(data))
			want, wantSum, err := s.countImportChanges(ctx, data, ImportModeMerge, localWrites{}, WorkflowResolution{Prefer: WorkflowOurs})
			require.NoError(t, err)
			got, err := s.DryRunStaged(ctx, stageDoc(t, data), ImportModeMerge, 0)
			require.NoError(t, err)
			assert.Equal(t, tc.want, want, "the in-memory count")
			assert.Equal(t, tc.want, got.Changes, "the staged count")
			assert.Equal(t, wantSum, got.StoreChecksum)
		})
	}
}

// The count does not depend on an earlier count: the scratch table of one dry run
// is emptied before the next, and a second run over the same staged file agrees.
func TestDryRunStaged_HistoryCountIsTheSameOnASecondRun(t *testing.T) {
	ctx := context.Background()
	s := liveStore(t, 4, true)
	data, err := s.Export(ctx, "", "")
	require.NoError(t, err)
	k := keyOf(data, 0)
	onNode(0, changeEntry("n1", k, "ev-x", histLater), changeEntry("n2", k, "ev-x", histLater))(data)
	require.NoError(t, RecomputeExportChecksum(data))
	st := stageDoc(t, data)
	for i := 0; i < 2; i++ {
		got, err := s.DryRunStaged(ctx, st, ImportModeMerge, 0)
		require.NoError(t, err)
		assert.Equal(t, int64(1), got.Changes, "run %d", i)
	}
}

// A replace of a store by a file that holds some of the same rows counts each node,
// dependency, agent and session once, not once for the delete and once for the
// write; the sequences it rebuilds count as the store holds them.
func TestDryRunStaged_AReplaceCountsASurvivingRowOnce(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name         string
		edit         dryRunEdit
		nodes, deps  int64
		agents, sess int64
	}{
		{name: "the file is the store", edit: func(*ExportData) {}, nodes: 4, deps: 3, agents: 1, sess: 1},
		{name: "two survivors, one new node, no agent", edit: func(d *ExportData) {
			added := stageNode("LIV-50", "fresh")
			added.Project, added.Seq = "LIV", 50
			d.Nodes = append(d.Nodes[:2:2], added)
			d.Dependencies = d.Dependencies[:1] // LIV-2 -> LIV-1, which the store holds
			d.Agents, d.Sessions = nil, nil
		}, nodes: 5, deps: 3, agents: 1, sess: 1},
		{name: "nothing in common", edit: func(d *ExportData) {
			only := stageNode("LIV-60", "other")
			only.Project, only.Seq = "LIV", 60
			d.Nodes, d.Dependencies = []exportNode{only}, nil
			d.Agents = []exportAgent{{AgentID: "ag-2", Project: "LIV", State: "idle"}}
			d.Sessions = nil
		}, nodes: 5, deps: 3, agents: 2, sess: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := liveStore(t, 4, false)
			_, err := s.writeDB.ExecContext(ctx, `INSERT INTO agents (agent_id, project) VALUES ('ag-1', 'LIV')`)
			require.NoError(t, err)
			_, err = s.writeDB.ExecContext(ctx, `INSERT INTO sessions (id, agent_id, project, started_at) VALUES ('s-1', 'ag-1', 'LIV', '2026-01-01T00:00:00Z')`)
			require.NoError(t, err)
			data, err := s.Export(ctx, "", "")
			require.NoError(t, err)
			require.Len(t, data.Agents, 1)
			require.Len(t, data.Sessions, 1)
			tc.edit(data)
			require.NoError(t, RecomputeExportChecksum(data))
			var sequences int64
			require.NoError(t, s.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sequences`).Scan(&sequences))
			got, err := s.DryRunStaged(ctx, stageDoc(t, data), ImportModeReplace, 0)
			require.NoError(t, err)
			assert.Equal(t, tc.nodes+tc.deps+tc.agents+tc.sess+sequences, got.Changes)
		})
	}
}
