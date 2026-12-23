// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/testutil/hostguard"
	"github.com/stretchr/testify/require"
)

// proofStateSQL counts what one answer writes, table by table: the event, the
// local row, the proof and the inbox ack, then the size of the comment list.
const proofStateSQL = `SELECT (SELECT count(*) FROM sync_events)||'/'||(SELECT count(*) FROM decision_local_writes)||'/'||
	(SELECT count(*) FROM decision_local_proofs)||'/'||(SELECT count(*) FROM agent_inbox_ack)||'/'||
	(SELECT length(coalesce(annotations,'')) FROM nodes WHERE id='MTIX-1')`

func proofState(t *testing.T, q rowQuerier) (state string) {
	t.Helper()
	require.NoError(t, q.QueryRowContext(t.Context(), proofStateSQL).Scan(&state))
	return state
}

// proofAnswer is the write of the addressee's answer to rewindRequest.
func proofAnswer(t *testing.T, s *Store, note string) DecisionCommentWrite {
	t.Helper()
	j, err := s.LoadDecisionJournal(t.Context(), rewindRequest)
	require.NoError(t, err)
	d, err := model.DecodeDecision(j.Events[0].Decision, j.Events[0].Author, false)
	require.NoError(t, err)
	raw := []byte(`{"v":1,"kind":"answer","request_key":"reply","target":"` + rewindRequest + `","note":"` + note +
		`","channel":"cli-tty","decider":{"kind":"user"}}`)
	return DecisionCommentWrite{Target: rewindRequest, Author: "human", To: "reader", AckAgent: "human", AckEvent: rewindRequest,
		RequestSHA256: d.PayloadSHA256,
		Build: func(DecisionCommentBuild) (DecisionCommentBuilt, error) {
			return DecisionCommentBuilt{Payload: raw, Body: "Answer"}, nil
		}}
}

// proofBoard is a board file with one open request to "human".
func proofBoard(t *testing.T) (s *Store, path string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "proof.db")
	s, err := New(path, slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	seedRecoveryMachineHash(t, s)
	seedTree(t, s)
	emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	return s, path
}

// MTIX-219.54 test 8: only a store that is opened read-only is read as one
// without proofs. On a writable store a lost table is an error for reads and
// writes; the next open for writing adds the table and fills in nothing.
func TestDecisionProof_MissingTable(t *testing.T) {
	s, db, id := decisionSnapshotFixture(t)
	j, err := s.LoadDecisionJournal(t.Context(), id)
	require.NoError(t, err)
	require.Contains(t, j.LocalProofs, id, "the board had a proof")
	rewindExec(t, db, "DROP TABLE decision_local_proofs")

	_, err = s.LoadDecisionJournal(t.Context(), id)
	require.ErrorContains(t, err, "decision_local_proofs is missing")

	ro, err := openReadOnlyStore(t.Context(), s.dbPath, slog.Default(), defaultOpenRetry(), "macfuse")
	require.NoError(t, err)
	j, err = ro.LoadDecisionJournal(t.Context(), id)
	require.NoError(t, err)
	require.Empty(t, j.LocalProofs)
	require.Contains(t, j.LocalWrites, id, "the other local facts are read")
	present, err := tableExists(t.Context(), ro.readDB, "decision_local_proofs")
	require.NoError(t, err)
	require.False(t, present)
	require.NoError(t, ro.Close())

	reopened, err := New(s.dbPath, slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	j, err = reopened.LoadDecisionJournal(t.Context(), id)
	require.NoError(t, err)
	require.Empty(t, j.LocalProofs, "nothing is filled in")
}

// A write does not bring a lost table back in silence: it stores nothing.
func TestDecisionProof_LostTable_RefusesTheWrite(t *testing.T) {
	s, _ := proofBoard(t)
	w := proofAnswer(t, s, "Yes")
	rewindExec(t, s.WriteDB(), "DROP TABLE decision_local_proofs")
	const events = "SELECT count(*) FROM sync_events"
	before := rewindScalar[int](t, s.WriteDB(), events)
	_, err := s.WriteDecisionComment(t.Context(), w)
	require.ErrorContains(t, err, "record decision proof")
	require.Equal(t, before, rewindScalar[int](t, s.WriteDB(), events))
}

// The table is lost and the index is invalid at the same time, by another
// connection: the rebuild must not bring the table back and hide the loss. Every
// write is refused until the board is opened again, which adds the table empty.
func TestDecisionProof_LostTableAndInvalidIndex_RefusesTheRebuild(t *testing.T) {
	for name, invalidate := range map[string]string{
		"identity row gone": "DELETE FROM decision_index_meta",
		"older projector":   "UPDATE decision_index_meta SET projector_version = 0",
	} {
		t.Run(name, func(t *testing.T) {
			s, path := proofBoard(t)
			_, err := s.WriteDecisionComment(t.Context(), proofAnswer(t, s, "Yes"))
			require.NoError(t, err)
			again := proofAnswer(t, s, "Once more")
			other, err := sql.Open("sqlite", path)
			require.NoError(t, err)
			t.Cleanup(func() { _ = other.Close() })
			rewindExec(t, other, "DROP TABLE decision_local_proofs")
			rewindExec(t, other, invalidate)
			before := lostProofState(t, other)

			_, err = s.WriteDecisionComment(t.Context(), again)
			require.ErrorIs(t, err, errDecisionProofsLost)
			require.ErrorIs(t, s.ReindexDecisions(t.Context()), errDecisionProofsLost)
			require.Equal(t, before, lostProofState(t, other))
			present, err := tableExists(t.Context(), other, "decision_local_proofs")
			require.NoError(t, err)
			require.False(t, present, "the refused writes leave the loss visible")
			require.NoError(t, s.Close())

			s, err = New(path, slog.Default())
			require.NoError(t, err)
			t.Cleanup(func() { _ = s.Close() })
			require.Zero(t, rewindScalar[int](t, s.WriteDB(), "SELECT count(*) FROM decision_local_proofs"))
			require.NoError(t, s.ReindexDecisions(t.Context()))
			require.Zero(t, rewindScalar[int](t, s.WriteDB(), "SELECT count(*) FROM decision_local_proofs"), "nothing is filled in")
		})
	}
}

// With a valid index the explicit rebuild refuses as well.
func TestDecisionProof_LostTable_RefusesTheReindex(t *testing.T) {
	s, _ := proofBoard(t)
	rewindExec(t, s.WriteDB(), "DROP TABLE decision_local_proofs")
	require.ErrorIs(t, s.ReindexDecisions(t.Context()), errDecisionProofsLost)
}

// lostProofState is proofState without the proof table, plus the index.
func lostProofState(t *testing.T, db *sql.DB) string {
	t.Helper()
	return rewindScalar[string](t, db, `SELECT (SELECT count(*) FROM sync_events)||'/'||(SELECT count(*) FROM decision_local_writes)||'/'||
		(SELECT count(*) FROM agent_inbox_ack)||'/'||(SELECT count(*) FROM decision_events)||'/'||
		(SELECT coalesce(max(projector_version),'none') FROM decision_index_meta)||'/'||
		(SELECT coalesce(annotations,'') FROM nodes WHERE id='MTIX-1')`)
}

// A board without a decision index has no proof table after an open either;
// the first decision write installs both.
func TestDecisionProof_BoardWithoutIndex_GetsTheTableWithIt(t *testing.T) {
	s, _ := releasedDecisionBoard(t)
	present, err := tableExists(t.Context(), s.readDB, "decision_local_proofs")
	require.NoError(t, err)
	require.False(t, present, "the open alone installs nothing on such a board")

	seedRecoveryMachineHash(t, s)
	seedTree(t, s)
	emitRewind(t, s, rewindRequest, "MTIX-1", model.OpComment, decisionComment)
	res, err := s.WriteDecisionComment(t.Context(), proofAnswer(t, s, "Yes"))
	require.NoError(t, err)
	require.Equal(t, res.EventID, rewindScalar[string](t, s.WriteDB(), "SELECT event_id FROM decision_local_proofs"))
}

const proofCrashEnv = "MTIX_PROOF_CRASH_DB"

// MTIX-219.54 test 33, crash: the process dies after it wrote the event, the
// local row, the proof and the ack, and before the commit. The reopened board
// has none of them, is consistent, and takes the same answer afterwards.
func TestDecisionProof_KilledInsideTheWrite_StoresNothing(t *testing.T) {
	if path := os.Getenv(proofCrashEnv); path != "" {
		dieInsideTheWrite(t, path)
		return
	}
	s, path := proofBoard(t)
	before := proofState(t, s.WriteDB())
	require.NoError(t, s.Close())

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDecisionProof_KilledInsideTheWrite_StoresNothing$", "-test.timeout=60s")
	cmd.Env = append(hostguard.Environ(), proofCrashEnv+"="+path)
	out, err := cmd.CombinedOutput()
	requireKilled(t, err, string(out))
	_, inside, found := strings.Cut(string(out), "inside the write: ")
	require.True(t, found, "the child did not reach the kill: %s", out)
	inside, _, _ = strings.Cut(inside, "\n")
	requireEachPartChanged(t, before, inside)

	s, err = New(path, slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.Equal(t, before, proofState(t, s.WriteDB()))
	require.Equal(t, "ok", rewindScalar[string](t, s.WriteDB(), "PRAGMA integrity_check"))
	_, err = s.WriteDecisionComment(t.Context(), proofAnswer(t, s, "Yes"))
	require.NoError(t, err)
	requireEachPartChanged(t, before, proofState(t, s.WriteDB()))
}

// requireKilled accepts only the forced end of the child. A test that returns an
// error, fails or runs into its time limit ends by itself and prints a verdict.
func requireKilled(t *testing.T, err error, out string) {
	t.Helper()
	require.NoError(t, t.Context().Err(), "the parent did not cancel the child")
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit, "the child must die: %s", out)
	for _, verdict := range []string{"FAIL", "PASS", "panic:", "fatal error:"} {
		require.NotContains(t, out, verdict, "the child ended by itself")
	}
	if runtime.GOOS == "windows" {
		return // a terminated process has an ordinary exit code there
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	require.True(t, ok)
	require.True(t, status.Signaled(), "the child exited with %d: %s", exit.ExitCode(), out)
	require.Equal(t, syscall.SIGKILL, status.Signal())
}

func requireEachPartChanged(t *testing.T, before, after string) {
	t.Helper()
	b, a := strings.Split(before, "/"), strings.Split(after, "/")
	require.Len(t, a, len(b))
	for i := range b {
		require.NotEqual(t, b[i], a[i], "part %d of %s and %s", i, before, after)
	}
}

// dieInsideTheWrite is the child process. A one-page cache lets SQLite move
// uncommitted pages to the WAL before the process kills itself.
func dieInsideTheWrite(t *testing.T, path string) {
	t.Helper()
	s, err := New(path, slog.Default())
	require.NoError(t, err)
	w := proofAnswer(t, s, strings.Repeat("n", 16000))
	rewindExec(t, s.WriteDB(), "PRAGMA cache_size = 1")
	err = s.withHistoryTx(t.Context(), historyScope{id: "MTIX-1"}, func(tx *sql.Tx) error {
		if _, err := s.writeDecisionTx(t.Context(), tx, "MTIX-1", w); err != nil {
			return err
		}
		fmt.Println("inside the write: " + proofState(t, tx))
		self, err := os.FindProcess(os.Getpid())
		if err != nil {
			return err
		}
		if err := self.Kill(); err != nil {
			return err
		}
		select {} // the kill is on its way
	})
	require.NoError(t, err)
}
