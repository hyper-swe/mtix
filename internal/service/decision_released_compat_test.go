// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/hyper-swe/mtix/internal/testutil/hostguard"
)

// Pin the released writer by tag and source commit.
const (
	tag054       = "v0.5.4-beta"
	tag054Commit = "5e9b641b36f37e5deb5a99fbee196d0d8a8ba2b1"
)

// compatRig drives one board through this build and the released binary.
type compatRig struct {
	t        *testing.T
	old, cur string
	env      []string
	relay    string // the shared relay folder
}

func newCompatRig(t *testing.T) *compatRig {
	t.Helper()
	repo := findGitRepository(t)
	tags := runIn(t, repo, cleanGitEnv(), "git", "tag", "--list", tag054)
	if strings.TrimSpace(tags) == "" {
		t.Fatalf("compatibility NOT RUN: fetch release tag %s (%s) to build the released binary", tag054, tag054Commit)
	}
	require.Equal(t, tag054Commit, strings.TrimSpace(runIn(t, repo, cleanGitEnv(), "git", "rev-parse", tag054+"^{commit}")))
	old := releasedMtix(t, tag054, tag054Commit)
	raw, err := os.ReadFile(old)
	require.NoError(t, err)
	t.Logf("released %s %s binary sha256 %x", tag054, tag054Commit, sha256.Sum256(raw))
	home := t.TempDir()
	r := &compatRig{t: t, old: old, cur: buildCurrentMtix(t),
		env: append(cleanGitEnv(), "HOME="+home, "GIT_CONFIG_GLOBAL="+filepath.Join(home, "gitconfig"),
			"GIT_AUTHOR_NAME=dev", "GIT_AUTHOR_EMAIL=dev@example.com", "GIT_COMMITTER_NAME=dev",
			"GIT_COMMITTER_EMAIL=dev@example.com")}
	return r
}

// buildCurrentMtix builds this checkout's mtix binary.
func buildCurrentMtix(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "mtix")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", out, "./cmd/mtix")
	cmd.Dir = findGitRepository(t)
	cmd.Env = hostguard.Environ()
	log, err := cmd.CombinedOutput()
	require.NoError(t, err, "build this checkout: %s", log)
	return out
}

func (r *compatRig) run(bin, dir string, args ...string) string {
	r.t.Helper()
	out := runIn(r.t, dir, r.env, bin, args...)
	side := "current"
	if bin == r.old {
		side = "released"
	}
	r.t.Logf("%s %v:\n%s", side, args, out)
	return out
}

// board makes an empty git working tree for a project.
func (r *compatRig) board() string {
	r.t.Helper()
	dir := r.t.TempDir()
	runIn(r.t, dir, r.env, "git", "init", "-q")
	return dir
}

func openCurrent(t *testing.T, dir string) (*sqlite.Store, *service.DecisionService) {
	t.Helper()
	st, err := sqlite.New(filepath.Join(dir, ".mtix", "data"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err, "this build opens the board")
	svc, err := service.NewDecisionService(service.NewSQLiteDecisionStore(st),
		service.DecisionConfig{Now: func() time.Time { return time.Now().UTC() }})
	require.NoError(t, err)
	return st, svc
}

func compatRequest(question string) model.DecisionRequest {
	return model.DecisionRequest{Question: question, Asker: model.DecisionActor{Kind: "agent"}, AnswerableBy: "user",
		Options: []model.DecisionOption{{ID: "approve", Label: "approve"}, {ID: "reject", Label: "reject"}}}
}

// cards lists every decision on the board by id.
func cards(t *testing.T, svc *service.DecisionService) map[string]service.DecisionView {
	t.Helper()
	page, err := svc.List(context.Background(), "founder", service.DecisionFilter{Limit: 200})
	require.NoError(t, err)
	byID := map[string]service.DecisionView{}
	for _, v := range page.Views {
		byID[v.ID] = v
	}
	return byID
}

// journalHas reads the board's journal read-only, without opening it as a store.
func journalHas(t *testing.T, dir string, ids ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, ".mtix", "data", "mtix.db")+"?mode=ro")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	for _, id := range ids {
		var n int
		require.NoError(t, db.QueryRow("SELECT count(*) FROM sync_events WHERE event_id=?", id).Scan(&n))
		require.Equal(t, 1, n, "event %s reached this board", id)
	}
}

func deletedOn(t *testing.T, dir, id string) bool {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, ".mtix", "data", "mtix.db")+"?mode=ro")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	var deleted sql.NullString
	require.NoError(t, db.QueryRow("SELECT deleted_at FROM nodes WHERE id=?", id).Scan(&deleted))
	return deleted.Valid && deleted.String != ""
}

// rebuiltAt reads when the decision index was last fully rebuilt ("" = never).
func rebuiltAt(t *testing.T, dir string) string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, ".mtix", "data", "mtix.db")+"?mode=ro")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	var at sql.NullString
	require.NoError(t, db.QueryRow("SELECT rebuilt_at FROM decision_index_meta WHERE id=1").Scan(&at))
	return at.String
}

// cardDigest is what a decision card shows, without ticket paths (a rename may
// change the prefix), times or viewer flags.
type cardDigest struct {
	Asker, To, Question, TicketUID string
	Card                           service.DecisionFoldCard
	Answers                        []service.DecisionAnswerView
	Events                         []string
}

// digests captures every card on the board by decision id.
func digests(t *testing.T, svc *service.DecisionService) map[string]cardDigest {
	t.Helper()
	out := map[string]cardDigest{}
	for id, v := range cards(t, svc) {
		d := cardDigest{Asker: v.Asker, To: v.To, Card: v.Card}
		if v.Request != nil {
			d.Question, d.TicketUID = v.Request.Question, v.Request.Ticket.UID
		}
		for _, a := range v.Answers {
			a.At = nil
			d.Answers = append(d.Answers, a)
		}
		for _, e := range v.Events {
			d.Events = append(d.Events, e.ID)
		}
		out[id] = d
	}
	return out
}

// TestReleased054_DecisionBoard_OpenApplyReconcileThenForcedRebuild is ADR-008
// §11.4 (MTIX-219.14): the tables are additive, a released binary opens a
// board that has them, applies decision comments and cascade deletes that
// carry path and cascade fields, and reconciles it with --rename-to. This
// build then reads the same cards, the decided ticket following the rename,
// before any new write, after automatic repair and after forced reindex.
func TestReleased054_DecisionBoard_OpenApplyReconcileThenForcedRebuild(t *testing.T) {
	r := newCompatRig(t)
	a, b := r.joinBoards()
	id, answer, child := r.seedDecisions(a)
	before, uid := r.applyRelay(a, b, id, answer, child)
	r.reconcileBoard(a, id, uid, before)
	r.upgradePeer(b, id, uid, before)
}

func (r *compatRig) joinBoards() (string, string) {
	t := r.t
	// This build seeds board A: a cascade target, a decided ticket, decisions.
	a := r.board()
	r.run(r.cur, a, "init", "--prefix", "CMP")
	// CMP-1, its child CMP-1.1, and CMP-2.
	r.run(r.cur, a, "create", "parent")
	r.run(r.cur, a, "create", "child", "--under", "CMP-1")
	r.run(r.cur, a, "create", "decided")

	// A released-binary peer B joins over the folder relay before any decision
	// or delete exists, so it tails every later record. A released peer that
	// bootstraps from a snapshot already holding decisions and deletes is not
	// covered here (MTIX-219.44): today it stalls (MTIX-64.22); joining first
	// avoids that, it does not fix it.
	relay := t.TempDir()
	r.relay = relay
	r.run(r.cur, a, "config", "set", "sync.relay.peer_id", "0123456789abcdef")
	r.run(r.cur, a, "config", "set", "sync.relay.require_auth", "false")
	r.run(r.cur, a, "sync", "relay", "init", relay, "--no-auth")
	r.run(r.cur, a, "config", "set", "sync.relay.dir", relay)
	r.run(r.cur, a, "sync", "relay", "tick")
	r.run(r.cur, a, "sync", "relay", "clone", "--export")
	b := r.board()
	r.run(r.old, b, "init", "--prefix", "CMP")
	r.run(r.old, b, "config", "set", "sync.relay.peer_id", "fedcba9876543210")
	r.run(r.old, b, "config", "set", "sync.relay.require_auth", "false")
	r.run(r.old, b, "config", "set", "sync.relay.dir", relay)
	r.run(r.old, b, "sync", "relay", "clone")
	r.run(r.old, b, "sync", "relay", "tick")
	return a, b
}

func (r *compatRig) seedDecisions(a string) (string, string, string) {
	t, ctx := r.t, r.t.Context()
	st, svc := openCurrent(t, a)
	d1, err := svc.Raise(ctx, service.RaiseRequest{Author: "agent-a", TicketID: "CMP-2", To: "founder", RequestKey: "k1", Request: compatRequest("Merge it?")})
	require.NoError(t, err)
	ans, err := svc.Answer(ctx, service.AnswerRequest{Ref: d1.EventID, Author: "founder", RequestKey: "a1",
		Answer: model.DecisionAnswer{Option: "approve", Note: "ok", Decider: model.DecisionActor{Kind: "user"}, Channel: "cli-tty"}})
	require.NoError(t, err)
	d2, err := svc.Raise(ctx, service.RaiseRequest{Author: "agent-a", TicketID: "CMP-1.1", To: "founder", RequestKey: "k2", Request: compatRequest("Ship the child?")})
	require.NoError(t, err)
	require.NoError(t, st.Close())
	proofs := compatProofs(t, a)
	require.Len(t, proofs, 3, "one proof for each decision written here")
	r.run(r.cur, a, "delete", "CMP-1", "--cascade") // delete payloads carry path and cascade
	r.run(r.cur, a, "comment", "CMP-2", "plain comment from this build")

	// S1: the released binary opens the board with the decision tables and writes to it.
	require.Contains(t, r.run(r.old, a, "list"), "CMP-2")
	r.run(r.old, a, "show", "CMP-2")
	r.run(r.old, a, "comment", "CMP-2", "comment from the released binary")
	r.run(r.old, a, "create", "made by the released binary") // CMP-3
	r.run(r.old, a, "delete", "CMP-3")
	require.Equal(t, proofs, compatProofs(t, a), "S1: the released binary leaves the proofs alone")
	st, svc = openCurrent(t, a)
	got := cards(t, svc)
	require.Equal(t, service.DecisionAnswered, got[d1.EventID].Card.State, "S1: the answered decision survives the old writer")
	require.Contains(t, got, d2.EventID, "S1: the open decision survives the old writer")
	require.True(t, got[d2.EventID].Card.TicketDeleted, "S1: the cascade-deleted ticket stays deleted on the card")
	// This build reads back what the released binary wrote.
	decided, err := st.GetNode(ctx, "CMP-2")
	require.NoError(t, err)
	var texts []string
	for _, an := range decided.Annotations {
		texts = append(texts, an.Text)
	}
	require.Contains(t, texts, "comment from the released binary", "S1: the released binary's comment")
	_, err = st.GetNode(ctx, "CMP-3")
	require.ErrorIs(t, err, model.ErrNotFound, "S1: the released binary's delete")
	require.True(t, deletedOn(t, a, "CMP-3"), "S1: CMP-3 was created, then deleted")
	require.NoError(t, st.Close())

	return d1.EventID, ans.EventID, d2.EventID
}

func (r *compatRig) applyRelay(a, b, id, answer, child string) (map[string]cardDigest, string) {
	t, ctx := r.t, r.t.Context()
	// S2: the released peer applies the decision comments and the deletes over the folder relay.
	r.run(r.cur, a, "sync", "relay", "tick")
	r.requireRelayHoldsNoProof(a, answer)
	tick := r.run(r.old, b, "sync", "relay", "tick")
	require.NotContains(t, tick, "quarantined", "S2: the released peer applies every record")
	require.NotContains(t, tick, "stalled", "S2: the released peer applies every record")
	journalHas(t, b, id, answer, child)
	require.True(t, deletedOn(t, b, "CMP-1"), "S2: the cascade root is deleted on the released peer")
	require.True(t, deletedOn(t, b, "CMP-1.1"), "S2: the cascade child is deleted on the released peer")
	r.run(r.old, b, "comment", "CMP-2", "comment from the released peer")
	r.run(r.old, b, "sync", "relay", "tick")
	back := r.run(r.cur, a, "sync", "relay", "tick")
	require.NotContains(t, back, "quarantined", "S2: this build applies the released peer's records")
	require.NotContains(t, back, "stalled", "S2: this build applies the released peer's records")

	// The cards this build shows before the reconcile, and the decided ticket.
	st, svc := openCurrent(t, a)
	node, err := st.GetNode(ctx, "CMP-2")
	require.NoError(t, err)
	var comments []string
	for _, a := range node.Annotations {
		comments = append(comments, a.Text)
	}
	require.Contains(t, comments, "comment from the released peer")
	before := digests(t, svc)
	require.Len(t, before, 2, "two decisions before the reconcile")
	require.Equal(t, service.DecisionAnswered, before[id].Card.State)
	require.Len(t, before[id].Answers, 1)
	require.Equal(t, "approve", before[id].Answers[0].Option)
	require.Equal(t, "ok", before[id].Answers[0].Note)
	require.Equal(t, "user", before[id].Answers[0].Decider.Kind)
	require.True(t, before[child].Card.TicketDeleted)
	uid, path, _, err := st.DecisionTicket(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "CMP-2", path)
	require.NotEmpty(t, uid)
	require.NoError(t, st.Close())
	return before, uid
}

func (r *compatRig) reconcileBoard(a, id, uid string, before map[string]cardDigest) {
	t, ctx := r.t, r.t.Context()
	// S3: the released binary reconciles the board that has the decision tables.
	r.run(r.old, a, "sync", "reconcile", "--rename-to", "NEW", "--yes")
	// The released writer renamed a pathless delete. Check the trigger
	// before any current command can consume its rebuild signal.
	requireCompatVersionZero(t, a)

	// (a) This build opens the reconciled board and reads it, forcing nothing.
	// The open itself repairs a stale index before any read (the ruled repair on
	// open, MTIX-219), so the rebuild has happened here; the cards stay the same
	// (assert: a failure here still lets (b) report).
	st, svc := openCurrent(t, a)
	// Read before any card is read, so that a later repair cannot pass for the
	// one of the open. 3 is this build's projector version.
	assert.Equal(t, 3, compatProjectorVersion(t, a), "(a) the open restored the index")
	assert.Equal(t, before, digests(t, svc), "(a) reconciled board, automatic rebuild: same cards")
	gotUID, gotPath, _, err := st.DecisionTicket(ctx, id)
	assert.NoError(t, err)
	assert.Equal(t, uid, gotUID, "(a) the decided ticket keeps its uid")
	assert.Equal(t, "NEW-2", gotPath, "(a) the decided ticket follows the rename")
	assert.NotEmpty(t, rebuiltAt(t, a), "(a) the open rebuilt the stale index")
	require.NoError(t, st.Close())

	// A maintained write after the repair leaves the same cards.
	r.run(r.cur, a, "comment", "NEW-2", "first write after the reconcile")
	st, svc = openCurrent(t, a)
	require.Equal(t, before, digests(t, svc), "reconciled board, after this build's write: same cards")
	view, err := svc.Show(ctx, id, "founder")
	require.NoError(t, err, "reconciled board: show")
	require.NotNil(t, view.Request)
	require.Equal(t, uid, view.Request.Ticket.UID, "reconciled board: show resolves the ticket")

	// (b) A forced full rebuild of the decision index (ADR-008 §3.3, the
	// "then rebuilds" step of §11.4) shows the same cards.
	_, err = st.WriteDB().ExecContext(ctx, "UPDATE decision_index_meta SET rebuilt_at='marker' WHERE id=1")
	require.NoError(t, err)
	require.Equal(t, "marker", rebuiltAt(t, a))
	require.NoError(t, st.ReindexDecisions(ctx))
	require.NotEqual(t, "marker", rebuiltAt(t, a))
	require.NotEmpty(t, rebuiltAt(t, a), "(b) the index was rebuilt")
	require.Equal(t, before, digests(t, svc), "(b) reconciled board, forced rebuild: same cards")
	gotUID, gotPath, _, err = st.DecisionTicket(ctx, id)
	require.NoError(t, err)
	require.Equal(t, uid, gotUID, "(b) the decided ticket keeps its uid")
	require.Equal(t, "NEW-2", gotPath, "(b) the decided ticket follows the rename")
	require.NoError(t, st.Close())
}

func (r *compatRig) upgradePeer(b, id, uid string, before map[string]cardDigest) {
	t, ctx := r.t, r.t.Context()
	st, svc := openCurrent(t, b)
	require.Empty(t, cards(t, svc), "the old board reads as empty until its first write installs the index")
	require.NoError(t, st.Close())
	r.run(r.cur, b, "comment", "CMP-2", "first write after the upgrade")
	st, svc = openCurrent(t, b)
	require.Equal(t, before, digests(t, svc), "released peer: same cards")
	view, err := svc.Show(ctx, id, "founder")
	require.NoError(t, err, "released peer: show")
	require.NotNil(t, view.Request)
	require.Equal(t, uid, view.Request.Ticket.UID, "released peer: show resolves the ticket")
	require.NoError(t, st.Close())
	r.requireReleasedReopens(b, before)
}

func requireCompatVersionZero(t *testing.T, dir string) {
	t.Helper()
	require.Zero(t, compatProjectorVersion(t, dir))
}

func compatProjectorVersion(t *testing.T, dir string) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, ".mtix", "data", "mtix.db")+"?mode=ro")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	var version int
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT projector_version FROM decision_index_meta WHERE id=1").Scan(&version))
	return version
}

func TestReleased054_FirstDecision_ReadsThenKeyedRaise(t *testing.T) {
	r := newCompatRig(t)
	src := r.board()
	r.run(r.old, src, "--version")
	r.run(r.cur, src, "--version")
	r.run(r.old, src, "init", "--prefix", "CMP")
	r.run(r.old, src, "create", "Release decision")
	before := compatBoardHash(t, src)
	requireDecisionObjects(t, src, false)

	diagnostic, writable := r.board(), r.board()
	for _, dir := range []string{diagnostic, writable} {
		require.NoError(t, os.CopyFS(filepath.Join(dir, ".mtix"), os.DirFS(filepath.Join(src, ".mtix"))))
		require.Equal(t, before, compatBoardHash(t, dir))
	}
	r.checkReleasedDoctor(diagnostic)
	requireDecisionObjects(t, diagnostic, false)
	st, svc := openCurrent(t, writable)
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	page, err := svc.List(t.Context(), "founder", service.DecisionFilter{Limit: 10})
	require.NoError(t, err)
	require.Empty(t, page.Views)
	requireDecisionObjects(t, writable, false)
	require.Equal(t, before, compatBoardHash(t, src), "original after both reads")

	result, err := svc.Raise(t.Context(), service.RaiseRequest{
		Author: "agent-a", TicketID: "CMP-1", To: "founder",
		RequestKey: "first", Request: compatRequest("Release now?"),
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.EventID)
	requireDecisionObjects(t, writable, true)
	require.Contains(t, cards(t, svc), result.EventID)
	require.Equal(t, before, compatBoardHash(t, src), "original after raise on copy")
}

func compatBoardHash(t *testing.T, dir string) [sha256.Size]byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, ".mtix", "data", "mtix.db"))
	require.NoError(t, err)
	sum := sha256.Sum256(raw)
	t.Logf("board %s sha256 %x", dir, sum)
	return sum
}

func (r *compatRig) checkReleasedDoctor(dir string) {
	r.t.Helper()
	cmd := exec.CommandContext(r.t.Context(), r.cur, "doctor", "--json")
	cmd.Dir, cmd.Env = dir, r.env
	out, err := cmd.Output()
	require.NoError(r.t, err, "doctor: %s", out)
	var rows []service.DoctorResult
	require.NoError(r.t, json.Unmarshal(out, &rows))
	require.NotEmpty(r.t, rows)
	for _, row := range rows {
		require.NotEmpty(r.t, row.ID)
		require.False(r.t, strings.HasPrefix(row.ID, "decisions."), "unexpected row %s", row.ID)
	}
}

func requireDecisionObjects(t *testing.T, dir string, installed bool) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, ".mtix", "data", "mtix.db")+"?mode=ro")
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	rows, err := db.QueryContext(t.Context(), `SELECT type, name, tbl_name FROM sqlite_schema
		WHERE name GLOB 'decision_*' AND type IN ('table','trigger')`)
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	var tables, triggers []string
	for rows.Next() {
		var kind, name, target string
		require.NoError(t, rows.Scan(&kind, &name, &target))
		if kind == "trigger" {
			require.Equal(t, "sync_events", target)
			triggers = append(triggers, name)
		} else {
			tables = append(tables, name)
		}
	}
	require.NoError(t, rows.Err())
	if !installed {
		require.Empty(t, tables)
		require.Empty(t, triggers)
		return
	}
	require.ElementsMatch(t, []string{"decision_events", "decision_index", "decision_index_meta",
		"decision_local_writes", "decision_local_proofs", "decision_first_seen", "decision_local_meta", "decision_acks", "decision_ticket_refs"}, tables)
	require.ElementsMatch(t, []string{"decision_delete_removed", "decision_delete_changed", "decision_comment_changed"}, triggers)
}
