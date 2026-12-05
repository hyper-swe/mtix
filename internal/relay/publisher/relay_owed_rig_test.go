// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/relay/publisher"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/store"
	"github.com/stretchr/testify/require"
)

// Scenario helpers for the relay hold of events of a task with no logged
// creation (MTIX-112.17.16.37.2, design r3, audit r3). They drive the real
// store and the real publisher; nothing under test is mocked. The only
// wrapper is crashJournal, which stands in for a kill between two store
// writes.

// errSimulatedKill is what crashJournal returns in place of a store write
// that a kill -9 would have prevented.
var errSimulatedKill = errors.New("simulated kill between two store writes")

// commitReleaser is the store write that ends a release chunk (design r3
// section 2): ids is the event ids of the chunk.
type commitReleaser interface {
	CommitRelayRelease(ctx context.Context, ids []string, epoch uint16, nextRS uint64) error
}

// crashJournal fails the chosen write once, after the append already
// landed on the medium: the state a kill leaves for the next start.
type crashJournal struct {
	publisher.Journal
	failAdvanceAt int // 1-based call of AdvanceRelayPushCursor that is lost
	failCommitAt  int // 1-based call of CommitRelayRelease that is lost
	advances      int
	commits       int
}

func (c *crashJournal) AdvanceRelayPushCursor(ctx context.Context, seq int64, nextRS uint64) error {
	c.advances++
	if c.advances == c.failAdvanceAt {
		return errSimulatedKill
	}
	return c.Journal.AdvanceRelayPushCursor(ctx, seq, nextRS)
}

func (c *crashJournal) CommitRelayRelease(ctx context.Context, ids []string, epoch uint16, nextRS uint64) error {
	c.commits++
	if c.commits == c.failCommitAt {
		return errSimulatedKill
	}
	inner, ok := c.Journal.(commitReleaser)
	if !ok {
		return errors.New("the journal has no CommitRelayRelease")
	}
	return inner.CommitRelayRelease(ctx, ids, epoch, nextRS)
}

// task creates task id (under parent when set) and returns the event id of
// its creation.
func (r *rig) task(t *testing.T, id, parent string) string {
	t.Helper()
	r.created++
	depth := 0
	if parent != "" {
		depth = 1
	}
	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, r.store.CreateNode(context.Background(), &model.Node{
		ID: id, ParentID: parent, Project: "PROJ", Depth: depth, Seq: r.created,
		Title: "n" + id, Status: model.StatusOpen, Priority: model.PriorityMedium,
		Weight: 1.0, NodeType: model.NodeTypeStory, Creator: "test-agent",
		ContentHash: model.ComputeContentHash("n"+id, "", "", "", nil),
		CreatedAt:   now, UpdatedAt: now,
	}))
	return r.eventsOf(t, id, "create_node")[0]
}

// eventsOf returns the ids of the journal events of node id with op, in
// journal order.
func (r *rig) eventsOf(t *testing.T, id, op string) []string {
	t.Helper()
	rows, err := r.store.Query(context.Background(),
		`SELECT event_id FROM sync_events WHERE node_id = ? AND op_type = ? ORDER BY rowid`, id, op)
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	var ids []string
	for rows.Next() {
		var e string
		require.NoError(t, rows.Scan(&e))
		ids = append(ids, e)
	}
	require.NoError(t, rows.Err())
	return ids
}

// edit retitles task id and returns the ids of the events that journaled.
func (r *rig) edit(t *testing.T, id, title string) []string {
	t.Helper()
	return r.journaled(t, func() {
		require.NoError(t, r.store.UpdateNode(context.Background(), id, &store.NodeUpdate{Title: &title}))
	})
}

// journaled runs change and returns the ids of the journal events it added.
func (r *rig) journaled(t *testing.T, change func()) []string {
	t.Helper()
	ctx := context.Background()
	var before int64
	require.NoError(t, r.store.QueryRow(ctx, `SELECT COALESCE(MAX(rowid), 0) FROM sync_events`).Scan(&before))
	change()
	rows, err := r.store.Query(ctx, `SELECT event_id FROM sync_events WHERE rowid > ? ORDER BY rowid`, before)
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	var ids []string
	for rows.Next() {
		var e string
		require.NoError(t, rows.Scan(&e))
		ids = append(ids, e)
	}
	require.NoError(t, rows.Err())
	require.NotEmpty(t, ids, "the change journaled an event")
	return ids
}

// unlog removes the creation of task id from the journal, the state a merge
// import made before the store first synced leaves, and returns the function
// that puts it back as a later journal row, which is how a pulled creation
// arrives.
func (r *rig) unlog(t *testing.T, id string) (relog func()) {
	t.Helper()
	ctx := context.Background()
	w := r.store.WriteDB()
	var uid string
	require.NoError(t, r.store.QueryRow(ctx, `SELECT uid FROM nodes WHERE id = ?`, id).Scan(&uid))
	_, err := w.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS saved_creations AS SELECT * FROM sync_events WHERE 0`)
	require.NoError(t, err)
	_, err = w.ExecContext(ctx, `INSERT INTO saved_creations SELECT * FROM sync_events
		WHERE op_type = 'create_node' AND uid = ?`, uid)
	require.NoError(t, err)
	res, err := w.ExecContext(ctx, `DELETE FROM sync_events WHERE op_type = 'create_node' AND uid = ?`, uid)
	require.NoError(t, err)
	n, err := res.RowsAffected()
	require.NoError(t, err)
	require.Equal(t, int64(1), n, "the creation of %s was in the journal", id)
	return func() {
		t.Helper()
		res, err := w.ExecContext(ctx, `INSERT INTO sync_events SELECT * FROM saved_creations WHERE uid = ?`, uid)
		require.NoError(t, err)
		n, err := res.RowsAffected()
		require.NoError(t, err)
		require.Equal(t, int64(1), n, "the creation of %s arrived", id)
	}
}

// journalSeqs maps each of ids to its journal rowid.
func (r *rig) journalSeqs(t *testing.T, ids []string) map[string]int64 {
	t.Helper()
	seqs, err := r.store.LookupRelayJournalSeqs(context.Background(), ids)
	require.NoError(t, err)
	require.Len(t, seqs, len(ids))
	return seqs
}

// heldEdit is the state every hold test starts from: a logged task x, a
// task t whose creation is not in the journal, and edits of t.
type heldEdit struct {
	x     string   // event id of the creation of the logged task PROJ-1
	tc    string   // event id of the creation of PROJ-2 (not in the journal)
	e     []string // event ids of the edits of PROJ-2, journal order
	relog func()   // brings the creation of PROJ-2 back as a later row
}

const (
	loggedTask   = "PROJ-1"
	unloggedTask = "PROJ-2"
)

// newHeldEdit makes PROJ-1 and PROJ-2, edits PROJ-2 edits times, and removes
// the creation of PROJ-2 from the journal.
func (r *rig) newHeldEdit(t *testing.T, edits int) *heldEdit {
	t.Helper()
	h := &heldEdit{x: r.task(t, loggedTask, "")}
	h.tc = r.task(t, unloggedTask, "")
	for i := 0; i < edits; i++ {
		h.e = append(h.e, r.edit(t, unloggedTask, "edit "+string(rune('a'+i)))...)
	}
	h.relog = r.unlog(t, unloggedTask)
	return h
}

// where is one record on the medium.
type where struct {
	segment uint64
	flat    int // position in the whole stream
}

// medium is every record id on the medium, per segment, in stream order.
type medium struct {
	segs []uint64
	ids  [][]string
}

func (r *rig) medium(t *testing.T) medium {
	t.Helper()
	files, foreign, err := segment.ListSegments(r.segDir)
	require.NoError(t, err)
	require.Empty(t, foreign)
	var m medium
	for i, f := range files {
		res, err := segment.ScanFile(f.Path, segment.ScanOptions{
			Sealed: i < len(files)-1, Key: testKey, ExpectPeerID: testPeerID,
		})
		require.NoError(t, err, "segment %d", f.No)
		var ids []string
		for _, rec := range res.Records {
			var e struct {
				EventID string `json:"event_id"`
			}
			require.NoError(t, json.Unmarshal(rec.Payload, &e))
			ids = append(ids, e.EventID)
		}
		m.segs = append(m.segs, f.No)
		m.ids = append(m.ids, ids)
	}
	return m
}

// find lists every place event id is on the medium.
func (m medium) find(id string) []where {
	var out []where
	flat := 0
	for i, ids := range m.ids {
		for _, e := range ids {
			if e == id {
				out = append(out, where{segment: m.segs[i], flat: flat})
			}
			flat++
		}
	}
	return out
}

// segmentOnlyHolds reports whether every record of segment no is in want.
func (m medium) segmentOnlyHolds(no uint64, want []string) bool {
	set := map[string]bool{}
	for _, w := range want {
		set[w] = true
	}
	for i, ids := range m.ids {
		if m.segs[i] != no {
			continue
		}
		for _, e := range ids {
			if !set[e] {
				return false
			}
		}
	}
	return true
}

// requireAbsent fails when any of ids is on the medium.
func (r *rig) requireAbsent(t *testing.T, ids []string, why string) {
	t.Helper()
	m := r.medium(t)
	for _, id := range ids {
		require.Empty(t, m.find(id), "%s: event %s must not be on the medium", why, id)
	}
}

// requireReleasedOnceAfter fails unless the creation and every held event are
// on the medium exactly once, the held events after the creation, in journal
// order, in segments that carry nothing but held events.
func (r *rig) requireReleasedOnceAfter(t *testing.T, creation string, held []string) {
	t.Helper()
	m := r.medium(t)
	c := m.find(creation)
	require.Len(t, c, 1, "the creation is on the medium exactly once")
	prev := c[0].flat
	for _, id := range held {
		at := m.find(id)
		require.Len(t, at, 1, "held event %s is on the medium exactly once", id)
		require.Greater(t, at[0].flat, prev, "held event %s follows the creation and the held events before it", id)
		require.NotEqual(t, c[0].segment, at[0].segment, "a release run starts a fresh segment")
		require.True(t, m.segmentOnlyHolds(at[0].segment, held),
			"segment %d of %s carries only released events", at[0].segment, id)
		prev = at[0].flat
	}
}

// converge runs enough passes for every pending hold and release to settle.
// Every pass must succeed.
func (r *rig) converge(t *testing.T, p *publisher.Publisher) {
	t.Helper()
	for i := 0; i < 8; i++ {
		_, err := p.PublishPending(context.Background())
		require.NoError(t, err, "pass %d", i+1)
	}
}

// restart is a new publisher over the same store and medium: the next start
// after a kill. It runs the §5.7 start check on its first pass.
func (r *rig) restart(t *testing.T, cfg publisher.Config) *publisher.Publisher {
	t.Helper()
	p, err := publisher.New(cfg)
	require.NoError(t, err)
	return p
}
