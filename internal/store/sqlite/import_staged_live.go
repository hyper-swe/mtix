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
func (s *Store) storeChecksumTx(ctx context.Context, tx *sql.Tx) (string, error) {
	h := sha256.New()
	_, _ = h.Write([]byte(`{"nodes":`))
	nodes := &hashedArray{h: h}
	err := s.eachLiveNode(ctx, tx, func(n *exportNode) error {
		hist, err := s.liveHistoryOf(ctx, tx, taskHistoryKey(n))
		if err != nil {
			return err
		}
		n.History = readerViewHistory(hist)
		n.readerView = true
		return nodes.add(*n)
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

// eachLiveNode reads the live nodes in id order, a page at a time, normalizing
// node_type as Export does, and calls fn with each. The page's cursor is closed
// before fn runs.
func (s *Store) eachLiveNode(ctx context.Context, q planQuerier, fn func(n *exportNode) error) error {
	for after := ""; ; {
		page, err := s.readLiveNodePage(ctx, q, after)
		if err != nil {
			return err
		}
		for i := range page {
			if err := fn(&page[i]); err != nil {
				return err
			}
			after = page[i].ID
		}
		if len(page) < livePageRows {
			return nil
		}
	}
}

func (s *Store) readLiveNodePage(ctx context.Context, q planQuerier, after string) ([]exportNode, error) {
	rows, err := q.QueryContext(ctx, liveNodePageSQL, after, livePageRows)
	if err != nil {
		return nil, fmt.Errorf("query nodes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var page []exportNode
	for rows.Next() {
		n, err := scanExportNode(rows)
		if err != nil {
			return nil, fmt.Errorf("scan export node: %w", err)
		}
		canonicalizeNodeType(&n)
		page = append(page, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query nodes: %w", err)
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

func (s *Store) readLiveDepPage(ctx context.Context, q planQuerier, after exportDep) ([]exportDep, error) {
	rows, err := q.QueryContext(ctx, liveDepPageSQL, after.FromID, after.ToID, after.DepType, livePageRows)
	if err != nil {
		return nil, fmt.Errorf("query deps: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var page []exportDep
	for rows.Next() {
		var d exportDep
		if err := rows.Scan(&d.FromID, &d.ToID, &d.DepType, &d.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan export dep: %w", err)
		}
		page = append(page, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query deps: %w", err)
	}
	return page, nil
}

// liveHistoryOf returns the history of one task, oldest first, or nil when
// history.export is off or the task has none, as the export attaches it.
func (s *Store) liveHistoryOf(ctx context.Context, q planQuerier, key string) ([]exportHistoryEntry, error) {
	if !s.historyExportOn() {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx, liveHistoryOfSQL, key)
	if err != nil {
		return nil, fmt.Errorf("query task history: %w", err)
	}
	return scanHistoryRows(rows)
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
func scanHistoryRows(rows *sql.Rows) ([]exportHistoryEntry, error) {
	defer func() { _ = rows.Close() }()
	var out []exportHistoryEntry
	for rows.Next() {
		var e exportHistoryEntry
		var oldV, newV, ev sql.NullString
		if err := rows.Scan(&e.ID, &e.TaskUID, &e.TS, &e.Actor, &e.Origin, &e.Kind, &e.Field, &oldV, &newV, &ev); err != nil {
			return nil, fmt.Errorf("scan task history: %w", err)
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
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query task history: %w", err)
	}
	return out, nil
}
