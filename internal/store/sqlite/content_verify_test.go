// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// verifyStore makes a store with two tasks whose hashes are right; the second
// one has labels and every hashed field.
func verifyStore(t *testing.T) *sqlite.Store {
	t.Helper()
	s := newTestStore(t)
	at := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
	for i, n := range []*model.Node{
		{ID: "VC-1", Title: "one"},
		{ID: "VC-2", Title: "two", Description: "d", Prompt: "p", Acceptance: "a", Labels: []string{"z", "b"}},
	} {
		n.Project, n.Seq, n.Status, n.Priority = "VC", i+1, model.StatusOpen, model.PriorityMedium
		n.Weight, n.NodeType, n.CreatedAt, n.UpdatedAt = 1, model.NodeTypeEpic, at, at
		n.ContentHash = n.ComputeHash()
		require.NoError(t, s.CreateNode(context.Background(), n))
	}
	return s
}

// verifyExec runs statements on the writer pool, which has one connection.
func verifyExec(t *testing.T, s *sqlite.Store, stmts ...string) {
	t.Helper()
	for _, stmt := range stmts {
		_, err := s.WriteDB().ExecContext(context.Background(), stmt)
		require.NoError(t, err, stmt)
	}
}

// verifyDamageSQL makes integrity_check fail while every table stays readable.
var verifyDamageSQL = []string{`CREATE TABLE verify_damage (x INTEGER CHECK (x > 0))`,
	`PRAGMA ignore_check_constraints = ON`, `INSERT INTO verify_damage VALUES (-1)`, `PRAGMA ignore_check_constraints = OFF`}

// TestVerifyContent_EachHashedField_ChangesTheAnswer verifies that a change of
// any field of FR-3.7 made behind mtix is found, and no change of another field.
func TestVerifyContent_EachHashedField_ChangesTheAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, stmt string
		want       []string
	}{
		{"nothing", `UPDATE nodes SET title = title WHERE id = 'VC-2'`, nil},
		{"title", `UPDATE nodes SET title = 'x' WHERE id = 'VC-2'`, []string{"VC-2"}},
		{"description", `UPDATE nodes SET description = 'x' WHERE id = 'VC-2'`, []string{"VC-2"}},
		{"prompt", `UPDATE nodes SET prompt = NULL WHERE id = 'VC-2'`, []string{"VC-2"}},
		{"acceptance", `UPDATE nodes SET acceptance = 'x' WHERE id = 'VC-2'`, []string{"VC-2"}},
		{"labels", `UPDATE nodes SET labels = '["b"]' WHERE id = 'VC-2'`, []string{"VC-2"}},
		{"labels in another order", `UPDATE nodes SET labels = '["b","z"]' WHERE id = 'VC-2'`, nil},
		{"priority is not hashed", `UPDATE nodes SET priority = 1 WHERE id = 'VC-2'`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := verifyStore(t)
			verifyExec(t, s, tc.stmt)
			for _, id := range []string{"", "VC-2"} {
				check, err := s.VerifyContent(context.Background(), id)
				require.NoError(t, err)
				assert.Equal(t, tc.want, check.Mismatches, "id %q", id)
				assert.Empty(t, check.NoHash)
			}
		})
	}
}

// TestVerifyContent_BrokenLabels_AreAMismatch verifies that a task whose labels
// are no JSON list of strings is listed, also without a stored hash, and that
// the check goes on to the next task. VC-1 never had labels, so its stored hash
// is the hash of its other fields.
func TestVerifyContent_BrokenLabels_AreAMismatch(t *testing.T) {
	for _, labels := range []string{`{`, `{"a":"b"}`, `"a"`, `7`, `null`, ` null `, `[null]`, `["a",null]`, `["a",7]`, `[["a"]]`} {
		for name, hash := range map[string]string{"with its hash": "content_hash", "without a stored hash": "NULL"} {
			t.Run(labels+" "+name, func(t *testing.T) {
				s := verifyStore(t)
				verifyExec(t, s, `UPDATE nodes SET labels = '`+labels+`', content_hash = `+hash+` WHERE id = 'VC-1'`,
					`UPDATE nodes SET content_hash = 'badhash' WHERE id = 'VC-2'`)
				for id, want := range map[string][]string{"": {"VC-1", "VC-2"}, "VC-1": {"VC-1"}} {
					check, err := s.VerifyContent(context.Background(), id)
					require.NoError(t, err, "id %q", id)
					assert.Equal(t, want, check.Mismatches, "id %q", id)
					assert.Empty(t, check.NoHash, "id %q", id)
					assert.Equal(t, len(want), check.TotalNodes, "id %q", id)
				}
			})
		}
	}
}

// TestVerifyContent_NoLabels_IsNoFinding verifies that each way to store "no
// labels" is good: VC-1 matches its hash, and without a hash it is not checked.
func TestVerifyContent_NoLabels_IsNoFinding(t *testing.T) {
	for _, labels := range []string{`NULL`, `''`, `'[]'`, `' [ ] '`} {
		t.Run(labels, func(t *testing.T) {
			s := verifyStore(t)
			for _, step := range []struct {
				hash   string
				noHash []string
			}{{"content_hash", nil}, {"NULL", []string{"VC-1"}}} {
				verifyExec(t, s, `UPDATE nodes SET labels = `+labels+`, content_hash = `+step.hash+` WHERE id = 'VC-1'`)
				for _, id := range []string{"", "VC-1"} {
					check, err := s.VerifyContent(context.Background(), id)
					require.NoError(t, err, "id %q", id)
					assert.Empty(t, check.Mismatches, "id %q", id)
					assert.Equal(t, step.noHash, check.NoHash, "id %q", id)
				}
			}
		})
	}
}

// TestVerifyContent_SharedUID_NamesOnlyTheNodesAsked verifies that a check of
// one node reports the uid it shares, not one that two other nodes share.
func TestVerifyContent_SharedUID_NamesOnlyTheNodesAsked(t *testing.T) {
	s := verifyStore(t)
	at := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
	require.NoError(t, s.CreateNode(context.Background(), &model.Node{
		ID: "VC-3", Project: "VC", Seq: 3, Title: "three", Status: model.StatusOpen, Priority: model.PriorityMedium,
		Weight: 1, NodeType: model.NodeTypeEpic, CreatedAt: at, UpdatedAt: at,
	}))
	verifyExec(t, s, `DROP INDEX idx_nodes_uid`, `UPDATE nodes SET uid = 'same' WHERE id IN ('VC-1', 'VC-2')`)
	for id, shared := range map[string]bool{"": true, "VC-1": true, "VC-2": true, "VC-3": false} {
		check, err := s.VerifyContent(context.Background(), id)
		require.NoError(t, err)
		assert.Equal(t, shared, check.UIDReport != "", "id %q: %s", id, check.UIDReport)
	}
}

// damageVerifyFile overwrites bytes of the database file of an open store. All
// committed pages are moved from the WAL into the file first, and the reader
// pool keeps no connection, so the next read starts with an empty page cache
// and meets the damage on disk.
func damageVerifyFile(t *testing.T, s *sqlite.Store, offset int64, b []byte) {
	t.Helper()
	ctx := context.Background()
	var path string
	require.NoError(t, s.WriteDB().QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path))
	s.ReadDB().SetMaxIdleConns(0)
	var busy, logged, moved int
	require.NoError(t, s.WriteDB().QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logged, &moved))
	require.Zero(t, busy, "the checkpoint must be complete")
	f, err := os.OpenFile(path, os.O_RDWR, 0) //nolint:gosec // test-owned temp file
	require.NoError(t, err)
	_, err = f.WriteAt(b, offset)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

// TestVerifyContent_DamagedFile_IsAFinding verifies that real damage in the file
// is a finding for the board and for one node, also where SQLite reports it by
// failing the PRAGMA (the first two cases) or the read of the one node.
func TestVerifyContent_DamagedFile_IsAFinding(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"schema page", "malformed"},
		{"file header", "file is not a database"},
		{"page of the nodes table", "malformed"},
	} {
		for _, id := range []string{"", "VC-2"} {
			t.Run(tc.name+" id="+id, func(t *testing.T) {
				s := verifyStore(t)
				var root, size int64
				require.NoError(t, s.WriteDB().QueryRowContext(context.Background(),
					`SELECT rootpage, (SELECT page_size FROM pragma_page_size) FROM sqlite_schema WHERE name = 'nodes'`).Scan(&root, &size))
				switch tc.name {
				case "schema page":
					damageVerifyFile(t, s, 100, bytes.Repeat([]byte{0xff}, 12)) // the b-tree header of page 1
				case "file header":
					damageVerifyFile(t, s, 16, []byte{0x03, 0x00}) // a page size that is no power of two
				default:
					damageVerifyFile(t, s, (root-1)*size, bytes.Repeat([]byte{0xff}, int(size)))
				}
				check, err := s.VerifyContent(context.Background(), id)
				require.NoError(t, err)
				assert.NotEmpty(t, check.Integrity)
				assert.NotEqual(t, "ok", check.Integrity)
				assert.Contains(t, check.Unfinished, tc.want)
				assert.Empty(t, check.Mismatches)
			})
		}
	}
}

// TestVerifyContent_IDThatNamesDamage_IsNotFound verifies that an unknown id
// with the text of a SQLite error in it is not taken for damage.
func TestVerifyContent_IDThatNamesDamage_IsNotFound(t *testing.T) {
	_, err := verifyStore(t).VerifyContent(context.Background(), "SQLITE_CORRUPT")
	require.ErrorIs(t, err, model.ErrNotFound)
}

// TestVerifyContent_FailedRead verifies that a failed read is an error, except
// on a damaged database, where it must not hide the damage.
func TestVerifyContent_FailedRead(t *testing.T) {
	const noNodes = `ALTER TABLE nodes RENAME TO nodes_gone`
	t.Run("sound database", func(t *testing.T) {
		s := verifyStore(t)
		verifyExec(t, s, noNodes)
		for _, id := range []string{"", "VC-2"} {
			_, err := s.VerifyContent(context.Background(), id)
			require.ErrorContains(t, err, "read content for the hash check")
		}
	})
	t.Run("damaged database", func(t *testing.T) {
		s := verifyStore(t)
		verifyExec(t, s, append([]string{noNodes}, verifyDamageSQL...)...)
		check, err := s.VerifyContent(context.Background(), "")
		require.NoError(t, err)
		assert.Contains(t, check.Integrity, "CHECK constraint failed")
		assert.Contains(t, check.Unfinished, "read content for the hash check")
		_, err = s.VerifyContent(context.Background(), "VC-2")
		require.Error(t, err, "one node knows nothing about the damage")
	})
	t.Run("damage after a clean integrity_check", func(t *testing.T) {
		// integrity_check does not read views, so it says "ok" here, and the read
		// after it fails with SQLite's text for a damaged file.
		s := verifyStore(t)
		verifyExec(t, s, noNodes, `CREATE VIEW nodes AS SELECT * FROM "file is not a database"`)
		var integrity string
		require.NoError(t, s.ReadDB().QueryRowContext(context.Background(), `PRAGMA integrity_check`).Scan(&integrity))
		require.Equal(t, "ok", integrity)
		check, err := s.VerifyContent(context.Background(), "")
		require.NoError(t, err)
		assert.Contains(t, check.Integrity, "file is not a database", "the failed read replaces the ok")
		assert.Equal(t, check.Integrity, check.Unfinished)
	})
	t.Run("closed store", func(t *testing.T) {
		s := verifyStore(t)
		require.NoError(t, s.Close())
		_, err := s.VerifyContent(context.Background(), "")
		require.Error(t, err)
	})
	t.Run("cancelled", func(t *testing.T) {
		s := verifyStore(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := s.VerifyContent(ctx, "")
		require.ErrorIs(t, err, context.Canceled)
	})
}
