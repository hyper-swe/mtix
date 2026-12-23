// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service_test

import (
	"database/sql"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

// MTIX-219.54 parts of the released-binary board test (tests 20 and 32).

// compatProofs reads decision_local_proofs read-only; it fails without the table.
func compatProofs(t *testing.T, dir string) map[string][2]string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, ".mtix", "data", "mtix.db")+"?mode=ro")
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	rows, err := db.QueryContext(t.Context(), "SELECT event_id, decision_sha256, request_sha256 FROM decision_local_proofs")
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	out := map[string][2]string{}
	for rows.Next() {
		var id string
		var decision, request sql.NullString
		require.NoError(t, rows.Scan(&id, &decision, &request))
		out[id] = [2]string{decision.String, request.String}
	}
	require.NoError(t, rows.Err())
	return out
}

// requireRelayHoldsNoProof reads every file of the relay folder after the real
// binary published to it: the answer is there, its proof is not (test 20).
func (r *compatRig) requireRelayHoldsNoProof(a, answer string) {
	t := r.t
	t.Helper()
	proof := compatProofs(t, a)[answer]
	require.Len(t, proof[0], 64, "the answer has a decision digest")
	require.Len(t, proof[1], 64, "the answer has a request digest")
	found := false
	require.NoError(t, filepath.WalkDir(r.relay, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sent := string(raw)
		found = found || strings.Contains(sent, answer)
		for _, private := range []string{"decision_local_proofs", "decision_sha256", "request_sha256", proof[0], proof[1]} {
			require.NotContains(t, sent, private, "relay file %s", path)
		}
		return nil
	}))
	require.True(t, found, "a relay file holds the answer in plain text")
}

// requireReleasedReopens checks a board of the released binary that this build
// upgraded: the table is there and empty, the released binary still reads and
// writes the same file, and this build then reads the same cards (test 32).
func (r *compatRig) requireReleasedReopens(b string, before map[string]cardDigest) {
	t := r.t
	t.Helper()
	require.Empty(t, compatProofs(t, b), "the upgrade adds the table and fills nothing in")
	require.Contains(t, r.run(r.old, b, "list"), "CMP-2")
	r.run(r.old, b, "comment", "CMP-2", "released binary after the upgrade")
	require.Empty(t, compatProofs(t, b), "the released binary leaves the table alone")
	st, svc := openCurrent(t, b)
	defer func() { require.NoError(t, st.Close()) }()
	require.Equal(t, before, digests(t, svc), "upgraded peer after the released binary: same cards")
	for id, v := range cards(t, svc) {
		if v.Card.State == service.DecisionAnswered {
			require.True(t, v.Flags.AnsweredAsYouElsewhere, "%s: answered on the other board", id)
		}
	}
}
