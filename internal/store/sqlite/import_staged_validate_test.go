// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-2.3.2.3.1: the staged checks of an import (ValidateExport and the
// refusal of an empty import) give the in-memory checks' verdicts, error text
// and order, reading the staging tables. Written red-first.
package sqlite

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// validFile completes doc as an export writes it: sorted, counted, hashed.
func validFile(t *testing.T, doc *ExportData) *ExportData {
	t.Helper()
	require.NoError(t, RecomputeExportChecksum(doc))
	return doc
}

// validateCases are files ValidateExport accepts or rejects, one per check and
// one per pair of checks whose order decides the message.
func validateCases(t *testing.T) map[string]*ExportData {
	t.Helper()
	mk := func(mut func(d *ExportData)) *ExportData {
		d := &ExportData{Nodes: []exportNode{stageNode("STG-1", "a"), stageNode("STG-2", "b")},
			Dependencies: []exportDep{{FromID: "STG-1", ToID: "STG-2", DepType: "blocks", CreatedAt: "2026-01-01T00:00:00Z"}}}
		mut(d)
		return validFile(t, d)
	}
	badTS := func(e exportHistoryEntry) exportHistoryEntry { e.TS = "2026-01-01 00:00:00"; return e }
	entry := func(id, uid string) exportHistoryEntry {
		e := stageHistoryEntry(id, uid, "ev-"+id)
		e.Kind, e.Origin = "change", "local"
		return e
	}
	cases := map[string]*ExportData{
		"valid":              mk(func(*ExportData) {}),
		"valid empty":        validFile(t, &ExportData{}),
		"node count":         mk(func(d *ExportData) { d.NodeCount = 7 }),
		"checksum":           mk(func(d *ExportData) { d.Checksum = "00" }),
		"ids checksum":       mk(func(d *ExportData) { d.IDsChecksum = "ff" }),
		"node created_at":    mk(func(d *ExportData) { d.Nodes[1].CreatedAt = "" }),
		"node closed_at":     mk(func(d *ExportData) { d.Nodes[0].ClosedAt = "yesterday" }),
		"dep created_at":     mk(func(d *ExportData) { d.Dependencies[0].CreatedAt = "" }),
		"agent heartbeat":    mk(func(d *ExportData) { d.Agents = []exportAgent{{AgentID: "a", LastHeartbeat: "x"}} }),
		"session started_at": mk(func(d *ExportData) { d.Sessions = []exportSession{{ID: "s"}} }),
		"session ended_at": mk(func(d *ExportData) {
			d.Sessions = []exportSession{{ID: "s", StartedAt: "2026-01-01T00:00:00Z", EndedAt: "z"}}
		}),
		"inbox version":      mk(func(d *ExportData) { d.InboxJournal = &InboxJournal{Version: 9} }),
		"inbox checksum":     mk(func(d *ExportData) { d.InboxJournal = &InboxJournal{Version: 1, Checksum: "bad"} }),
		"node history ok":    mk(func(d *ExportData) { d.Nodes[0].History = []exportHistoryEntry{entry("h1", "STG-1")} }),
		"node history other": mk(func(d *ExportData) { d.Nodes[0].History = []exportHistoryEntry{entry("h1", "STG-2")} }),
		"node history ts":    mk(func(d *ExportData) { d.Nodes[1].History = []exportHistoryEntry{badTS(entry("h1", "STG-2"))} }),
		"orphan on live":     mk(func(d *ExportData) { d.History = []exportHistoryEntry{entry("o1", "STG-2")} }),
		"orphan ok":          mk(func(d *ExportData) { d.History = []exportHistoryEntry{entry("o1", "gone")} }),
		"orphan bad kind": mk(func(d *ExportData) {
			e := entry("o1", "gone")
			e.Kind = "nonsense"
			d.History = []exportHistoryEntry{e}
		}),
		"orphan no actor": mk(func(d *ExportData) {
			e := entry("o1", "gone")
			e.Actor = ""
			d.History = []exportHistoryEntry{e}
		}),
		"live by uid": mk(func(d *ExportData) {
			d.Nodes[0].UID = "uid-1"
			d.History = []exportHistoryEntry{entry("o1", "uid-1")}
		}),
		// Several faults: the first check in ValidateExport's order names the error.
		"time before history": mk(func(d *ExportData) {
			d.Nodes[1].UpdatedAt = ""
			d.History = []exportHistoryEntry{entry("o1", "STG-1")}
		}),
		"count before checksum": mk(func(d *ExportData) { d.NodeCount, d.Checksum = 9, "00" }),
		"node time before dep time": mk(func(d *ExportData) {
			d.Nodes[1].CreatedAt, d.Dependencies[0].CreatedAt = "", ""
		}),
		"inbox before history": mk(func(d *ExportData) {
			d.InboxJournal = &InboxJournal{Version: 2}
			d.History = []exportHistoryEntry{entry("o1", "STG-1")}
		}),
		"first node history first": mk(func(d *ExportData) {
			d.Nodes[0].History = []exportHistoryEntry{entry("h1", "STG-2")}
			d.Nodes[1].History = []exportHistoryEntry{badTS(entry("h2", "STG-2"))}
		}),
	}
	for name, doc := range stageFixtures() {
		cases["fixture "+name] = validFile(t, doc)
	}
	return cases
}

func stageDoc(t *testing.T, doc *ExportData) *StagedExport {
	t.Helper()
	raw, err := json.Marshal(doc)
	require.NoError(t, err)
	st, err := StageExport(context.Background(), bytes.NewReader(raw), t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	return st
}

// The staged check gives ValidateExport's verdict, with its exact text, on the
// file as written and read back (so the in-memory side sees what a reader sees).
func TestStagedValidate_MatchesValidateExport(t *testing.T) {
	rejected := 0
	for name, doc := range validateCases(t) {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(doc)
			require.NoError(t, err)
			read, err := DecodeExportData(bytes.NewReader(raw))
			require.NoError(t, err)
			want := ValidateExport(read)
			got := stageDoc(t, doc).Validate(context.Background())
			if want == nil {
				require.NoError(t, got)
				return
			}
			rejected++
			require.Error(t, got)
			assert.Equal(t, want.Error(), got.Error())
			assert.ErrorIs(t, got, model.ErrInvalidInput)
		})
	}
	require.GreaterOrEqual(t, rejected, 20, "the table must reject files for every check")
}

// stageRaw stages the export text raw as the reader gets it from a file.
func stageRaw(t *testing.T, raw []byte) *StagedExport {
	t.Helper()
	st, err := StageExport(context.Background(), bytes.NewReader(raw), t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	return st
}

// sameVerdict runs ValidateExport and the staged check on the export text raw and
// returns whether the file was rejected, after requiring the same verdict and text.
func sameVerdict(t *testing.T, raw []byte) bool {
	t.Helper()
	read, err := DecodeExportData(bytes.NewReader(raw))
	require.NoError(t, err)
	want := ValidateExport(read)
	got := stageRaw(t, raw).Validate(context.Background())
	if want == nil {
		require.NoError(t, got)
		return false
	}
	require.Error(t, got)
	assert.Equal(t, want.Error(), got.Error())
	assert.ErrorIs(t, got, model.ErrInvalidInput)
	return true
}

// Every export in testdata (the golden exports of the format, of the base
// compatibility check and of the snapshot references, in their 1.x and 2.x
// forms) gives the staged check ValidateExport's verdict and text, as written
// and with each check's fault put into it: the number of nodes, the checksum, a
// node and a dependency time, an orphan history entry, and the inbox journal.
func TestStagedValidate_MatchesValidateExportOnTheTestdataExports(t *testing.T) {
	files, err := filepath.Glob("testdata/*.json")
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(files), 6, "the testdata exports")
	faults := map[string]func(d *ExportData){
		"node count": func(d *ExportData) { d.NodeCount += 7 },
		"checksum":   func(d *ExportData) { d.Checksum = "00" },
		"node time": func(d *ExportData) {
			if len(d.Nodes) > 0 {
				d.Nodes[0].CreatedAt = ""
			}
		},
		"dep time": func(d *ExportData) {
			if len(d.Dependencies) > 0 {
				d.Dependencies[0].CreatedAt = ""
			}
		},
		"orphan history": func(d *ExportData) {
			e := stageHistoryEntry("o1", "gone", "ev-o1")
			e.Kind, e.Origin, e.TS = "change", "local", "yesterday"
			d.History = append(d.History, e)
		},
		"inbox journal": func(d *ExportData) { d.InboxJournal = &InboxJournal{Version: 9} },
	}
	rejected := 0
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file)
			require.NoError(t, err)
			sameVerdict(t, raw)
			for name, fault := range faults {
				t.Run(name, func(t *testing.T) {
					doc, err := DecodeExportData(bytes.NewReader(raw))
					require.NoError(t, err)
					fault(doc)
					faulty, err := json.Marshal(doc)
					require.NoError(t, err)
					if sameVerdict(t, faulty) {
						rejected++
					}
				})
			}
		})
	}
	require.Greater(t, rejected, len(files), "the faults must reject files")
}

func TestStagedValidate_NilStagedExportIsRejected(t *testing.T) {
	var st *StagedExport
	want := ValidateExport(nil)
	require.Error(t, want)
	got := st.Validate(context.Background())
	require.Error(t, got)
	assert.Equal(t, want.Error(), got.Error())
	assert.ErrorIs(t, got, model.ErrInvalidInput)
}

// refuseEmptyImport from staging: the same refusal and text as the in-memory
// guard, and the same no-ops (a node in the file, force, an empty store).
func TestStagedRefuseEmpty_MatchesRefuseEmptyImport(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		nodes  int
		force  bool
		seeded bool
	}{
		{"empty into populated", 0, false, true}, {"forced", 0, true, true},
		{"empty into empty", 0, false, false}, {"has nodes", 1, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newInternalTestStore(t)
			if tc.seeded {
				require.NoError(t, s.CreateNode(ctx, &model.Node{ID: "STG-1", Project: "STG", Seq: 1, Title: "t",
					Status: model.StatusOpen, Priority: model.PriorityMedium, Weight: 1, NodeType: model.NodeTypeEpic,
					ContentHash: "h", CreatedAt: stagedNow(), UpdatedAt: stagedNow()}))
			}
			doc := &ExportData{}
			for i := 0; i < tc.nodes; i++ {
				doc.Nodes = append(doc.Nodes, stageNode("STG-9", "x"))
			}
			validFile(t, doc)
			want := s.refuseEmptyImport(ctx, doc, tc.force)
			got := s.ValidateStaged(ctx, stageDoc(t, doc), tc.force)
			if want == nil {
				require.NoError(t, got)
				return
			}
			require.Error(t, got)
			assert.Equal(t, want.Error(), got.Error())
			assert.ErrorIs(t, got, model.ErrInvalidInput)
		})
	}
}

// ValidateStaged checks the file before it asks about the store, as Import does:
// a file that fails validation is not reported as an empty import.
func TestValidateStaged_ValidationComesBeforeTheEmptyRefusal(t *testing.T) {
	ctx := context.Background()
	s := newInternalTestStore(t)
	require.NoError(t, s.CreateNode(ctx, &model.Node{ID: "STG-1", Project: "STG", Seq: 1, Title: "t",
		Status: model.StatusOpen, Priority: model.PriorityMedium, Weight: 1, NodeType: model.NodeTypeEpic,
		ContentHash: "h", CreatedAt: stagedNow(), UpdatedAt: stagedNow()}))
	doc := validFile(t, &ExportData{})
	doc.Checksum = "00"
	err := s.ValidateStaged(ctx, stageDoc(t, doc), false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "checksum verification failed")
}

func stagedNow() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
