// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"hash"

	"github.com/hyper-swe/mtix/internal/model"
)

// Bounded-memory import, slice 3.1 (MTIX-2.3.2.3.1, FR-7.8). The live store is
// read by indexed, paged queries, one page of rows in memory, never the board
// as slices.

// livePageRows is how many live rows are read at a time.
const livePageRows = 64

// storeChecksumTx returns the export checksum of the store's nodes and
// dependencies (and, with history.export on, of its history), read through tx
// and equal to the checksum Export computes: it hashes the canonical document
// {"nodes":..,"deps":..,"history":..} element by element, the elements in the
// order Export sorts them, each in the reader view (computeExportChecksumH).
// The staged equivalent of the checksum that countImportChanges reads and that
// IfStoreUnchanged compares (import_checks.go), pinned by
// TestStoreChecksum_MatchesExportChecksum.
func (s *Store) storeChecksumTx(ctx context.Context, tx *sql.Tx) (string, error) {
	h := sha256.New()
	_, _ = h.Write([]byte(`{"nodes":`))
	nodes := &hashedArray{h: h}
	err := s.eachLiveNodePage(ctx, tx, func(page []exportNode) error {
		return s.hashNodePage(ctx, tx, nodes, page)
	})
	if err != nil {
		return "", err
	}
	nodes.finish()
	_, _ = h.Write([]byte(`,"deps":`))
	deps := &hashedArray{h: h}
	if err := s.eachLiveDep(ctx, tx, func(d exportDep) error { return deps.add(d) }); err != nil {
		return "", err
	}
	deps.finish()
	// The history key is written only when some entry names no node.
	orphans := &hashedArray{h: h, open: `,"history":[`}
	if err := s.eachOrphan(ctx, tx, func(e exportHistoryEntry) error {
		e.readerView = true
		return orphans.add(e)
	}); err != nil {
		return "", err
	}
	orphans.finishIfAny()
	_, _ = h.Write([]byte(`}`))
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// hashNodePage hashes the nodes of one page, each with the history Export
// attaches to it, in the reader view.
func (s *Store) hashNodePage(ctx context.Context, q planQuerier, nodes *hashedArray, page []exportNode) error {
	hist, err := s.liveHistoryOfPage(ctx, q, page)
	if err != nil {
		return err
	}
	for i := range page {
		n := &page[i]
		n.History = readerViewHistory(hist[i])
		n.readerView = true
		if err := nodes.add(*n); err != nil {
			return err
		}
	}
	return nil
}

// hashedArray writes a JSON array into a hash element by element. Each element
// is encoded, decoded and encoded again, as computeExportChecksumH hashes it
// (MTIX-107.39). An array of no elements is null, as the checksum document has
// it for a nil slice, unless open names another opening (the optional history).
type hashedArray struct {
	h    hash.Hash
	open string
	n    int
}

func (a *hashedArray) add(v any) error {
	first, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal for checksum: %w", err)
	}
	var second []byte
	switch v.(type) {
	case exportNode:
		second, err = reencode[exportNode](first)
	case exportDep:
		second, err = reencode[exportDep](first)
	default:
		second, err = reencode[exportHistoryEntry](first)
	}
	if err != nil {
		return err
	}
	switch {
	case a.n > 0:
		_, _ = a.h.Write([]byte(","))
	case a.open != "":
		_, _ = a.h.Write([]byte(a.open))
	default:
		_, _ = a.h.Write([]byte("["))
	}
	_, _ = a.h.Write(second)
	a.n++
	return nil
}

// finish closes the array: "]", or "null" when it had no element.
func (a *hashedArray) finish() {
	if a.n == 0 {
		_, _ = a.h.Write([]byte("null"))
		return
	}
	_, _ = a.h.Write([]byte("]"))
}

// finishIfAny closes an optional array, writing nothing when it had no element.
func (a *hashedArray) finishIfAny() {
	if a.n > 0 {
		_, _ = a.h.Write([]byte("]"))
	}
}

// afterClose is the error of a read that ends with closeErr, the result of
// closing its cursor: err when the read had failed (the earlier error is not
// hidden), else the close failure wrapped, else nil (CLAUDE.md: no error is
// dropped). Use: defer func() { err = afterClose(rows.Close(), "node", err) }().
func afterClose(closeErr error, what string, err error) error {
	if closeErr != nil && err == nil {
		return fmt.Errorf("close the %s cursor: %w", what, closeErr)
	}
	return err
}

// eachLiveNodePage reads the live nodes in id order, a page at a time,
// normalizing node_type as Export does, and calls fn with each page. The page's
// cursor is closed before fn runs.
func (s *Store) eachLiveNodePage(ctx context.Context, q planQuerier, fn func(page []exportNode) error) error {
	for after := ""; ; {
		page, err := s.readLiveNodePage(ctx, q, after)
		if err != nil {
			return err
		}
		if len(page) > 0 {
			if err := fn(page); err != nil {
				return err
			}
			after = page[len(page)-1].ID
		}
		if len(page) < livePageRows {
			return nil
		}
	}
}

func (s *Store) readLiveNodePage(ctx context.Context, q planQuerier, after string) (page []exportNode, err error) {
	rows, queryErr := q.QueryContext(ctx, liveNodePageSQL, after, livePageRows)
	if queryErr != nil {
		return nil, fmt.Errorf("query nodes: %w", queryErr)
	}
	defer func() { err = afterClose(rows.Close(), "node", err) }()
	for rows.Next() {
		n, scanErr := scanExportNode(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan export node: %w", scanErr)
		}
		canonicalizeNodeType(&n)
		page = append(page, n)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("query nodes: %w", rowsErr)
	}
	return page, nil
}

// canonicalizeNodeType sets node_type to the depth-derived value, as Export
// does (MTIX-12), so a legacy stored value does not change the checksum.
func canonicalizeNodeType(n *exportNode) {
	n.NodeType = string(model.NodeTypeForDepth(n.Depth))
}

// eachLiveDep reads the live dependencies in key order, a page at a time.
func (s *Store) eachLiveDep(ctx context.Context, q planQuerier, fn func(d exportDep) error) error {
	last := exportDep{}
	for {
		page, err := s.readLiveDepPage(ctx, q, last)
		if err != nil {
			return err
		}
		for _, d := range page {
			if err := fn(d); err != nil {
				return err
			}
			last = d
		}
		if len(page) < livePageRows {
			return nil
		}
	}
}

func (s *Store) readLiveDepPage(ctx context.Context, q planQuerier, after exportDep) (page []exportDep, err error) {
	rows, queryErr := q.QueryContext(ctx, liveDepPageSQL, after.FromID, after.ToID, after.DepType, livePageRows)
	if queryErr != nil {
		return nil, fmt.Errorf("query deps: %w", queryErr)
	}
	defer func() { err = afterClose(rows.Close(), "dependency", err) }()
	for rows.Next() {
		var d exportDep
		if scanErr := rows.Scan(&d.FromID, &d.ToID, &d.DepType, &d.CreatedAt); scanErr != nil {
			return nil, fmt.Errorf("scan export dep: %w", scanErr)
		}
		page = append(page, d)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("query deps: %w", rowsErr)
	}
	return page, nil
}

// liveHistoryOfPage returns the history Export attaches to each node of page,
// aligned with page, oldest first, from one query for the whole page. Export
// puts an entry on ONE node: when several nodes carry a history key (a store
// with duplicate uids, or a uid that is another node's id), the last of them in
// id order. A key's history therefore goes to the last page node with the key,
// and to none when a node of a later page has it. Nothing is read when
// history.export is off.
func (s *Store) liveHistoryOfPage(ctx context.Context, q planQuerier, page []exportNode) ([][]exportHistoryEntry, error) {
	out := make([][]exportHistoryEntry, len(page))
	if !s.historyExportOn() {
		return out, nil
	}
	keys := pageKeys(page)
	byKey, err := s.liveHistoryOfKeys(ctx, q, keys)
	if err != nil || len(byKey) == 0 {
		return out, err
	}
	owner := make(map[string]int, len(byKey)) // key with history -> its last page node
	var held []string
	for i := range page {
		if k := taskHistoryKey(&page[i]); len(byKey[k]) > 0 {
			if _, seen := owner[k]; !seen {
				held = append(held, k)
			}
			owner[k] = i
		}
	}
	later, err := s.keysHeldAfter(ctx, q, held, page[len(page)-1].ID)
	if err != nil {
		return nil, err
	}
	for k, i := range owner {
		if !later[k] {
			out[i] = byKey[k]
		}
	}
	return out, nil
}

// pageKeys returns the distinct history keys of the nodes of page.
func pageKeys(page []exportNode) []string {
	seen := make(map[string]bool, len(page))
	keys := make([]string, 0, len(page))
	for i := range page {
		if k := taskHistoryKey(&page[i]); !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	return keys
}

// keyArgs binds keys to the livePageRows placeholders of liveKeyMarks, the
// unused ones NULL (which equals nothing), followed by tail.
func keyArgs(keys []string, tail ...any) []any {
	args := make([]any, livePageRows, livePageRows+len(tail))
	for i, k := range keys {
		args[i] = k
	}
	return append(args, tail...)
}

// liveHistoryOfKeys reads the history of up to livePageRows tasks by key, each
// task's entries oldest first.
func (s *Store) liveHistoryOfKeys(ctx context.Context, q planQuerier, keys []string) (map[string][]exportHistoryEntry, error) {
	rows, err := q.QueryContext(ctx, liveHistoryPageSQL, keyArgs(keys)...)
	if err != nil {
		return nil, fmt.Errorf("query task history: %w", err)
	}
	list, err := scanHistoryRows(rows)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string][]exportHistoryEntry, len(keys))
	for _, e := range list {
		byKey[e.TaskUID] = append(byKey[e.TaskUID], e)
	}
	return byKey, nil
}

// keysHeldAfter reports which of keys (at most livePageRows) are the history
// key of a node whose id is after id: by uid, or by id for a node without one.
func (s *Store) keysHeldAfter(ctx context.Context, q planQuerier, keys []string, id string) (map[string]bool, error) {
	held := make(map[string]bool)
	for _, query := range []string{liveUIDHeldAfterSQL, liveIDHeldAfterSQL} {
		if err := collectStrings(ctx, q, query, keyArgs(keys, id), held); err != nil {
			return nil, err
		}
	}
	return held, nil
}

// collectStrings runs query, whose rows are one text column, and marks each in set.
func collectStrings(ctx context.Context, q planQuerier, query string, args []any, set map[string]bool) (err error) {
	rows, queryErr := q.QueryContext(ctx, query, args...)
	if queryErr != nil {
		return fmt.Errorf("look up the history keys of later nodes: %w", queryErr)
	}
	defer func() { err = afterClose(rows.Close(), "history key", err) }()
	for rows.Next() {
		var k string
		if scanErr := rows.Scan(&k); scanErr != nil {
			return fmt.Errorf("scan a history key: %w", scanErr)
		}
		set[k] = true
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("look up the history keys of later nodes: %w", rowsErr)
	}
	return nil
}

// eachOrphan reads the history entries that name no live node, in the export's
// order, a page at a time. It reads nothing when history.export is off.
func (s *Store) eachOrphan(ctx context.Context, q planQuerier, fn func(e exportHistoryEntry) error) error {
	if !s.historyExportOn() {
		return nil
	}
	var last exportHistoryEntry
	for {
		rows, err := q.QueryContext(ctx, liveOrphanPageSQL, last.TaskUID, last.TS, last.ID, livePageRows)
		if err != nil {
			return fmt.Errorf("query task history: %w", err)
		}
		page, err := scanHistoryRows(rows)
		if err != nil {
			return err
		}
		for _, e := range page {
			if err := fn(e); err != nil {
				return err
			}
			last = e
		}
		if len(page) < livePageRows {
			return nil
		}
	}
}

// scanHistoryRows reads every row of rows (the history columns of
// readExportHistory) and closes it.
func scanHistoryRows(rows *sql.Rows) (out []exportHistoryEntry, err error) {
	defer func() { err = afterClose(rows.Close(), "task history", err) }()
	for rows.Next() {
		var e exportHistoryEntry
		var oldV, newV, ev sql.NullString
		if scanErr := rows.Scan(&e.ID, &e.TaskUID, &e.TS, &e.Actor, &e.Origin, &e.Kind, &e.Field, &oldV, &newV, &ev); scanErr != nil {
			return nil, fmt.Errorf("scan task history: %w", scanErr)
		}
		if oldV.Valid {
			e.Old = &oldV.String
		}
		if newV.Valid {
			e.New = &newV.String
		}
		e.EventID = ev.String
		out = append(out, e)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("query task history: %w", rowsErr)
	}
	return out, nil
}
