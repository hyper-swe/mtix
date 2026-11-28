// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hyper-swe/mtix/internal/model"
)

// Bounded-memory import, slice 3.1 (MTIX-2.3.2.3.1, FR-7.8). The checks Import
// makes of the file before it writes, from the staging tables: one staged
// element in memory at a time. The verdicts, the error text and the order of
// the checks are ValidateExport's and refuseEmptyImport's.

// Validate runs ValidateExport's checks on the staged export: node_count and
// the checksums (Verify), every time value, the inbox journal, and the task
// history, in that order, with the same errors.
func (st *StagedExport) Validate(ctx context.Context) error {
	if st == nil {
		return fmt.Errorf("import data is nil: %w", model.ErrInvalidInput)
	}
	if err := st.Verify(ctx); err != nil {
		return err
	}
	if err := st.validateTimes(ctx); err != nil {
		return err
	}
	if err := validateInboxJournal(st.Header.InboxJournal); err != nil {
		return err
	}
	return st.validateHistory(ctx)
}

// ValidateStaged is what Import checks of a file before it writes: the staged
// export validates (StagedExport.Validate), then an empty file is refused when
// the store is not empty, unless force (refuseEmptyImport).
func (s *Store) ValidateStaged(ctx context.Context, st *StagedExport, force bool) error {
	if err := st.Validate(ctx); err != nil {
		return err
	}
	return s.refuseEmptyCount(ctx, st.NodeCount(), force)
}

// eachStagedRow reads the staged elements of one kind in file order, a page at a
// time, and closes each page's cursor before it calls fn, so fn may write to
// the staging database.
func (st *StagedExport) eachStagedRow(ctx context.Context, kind stageKind, fn func(body []byte) error) error {
	for after := -1; ; {
		page, err := st.readRowPage(ctx, kind, after)
		if err != nil {
			return err
		}
		for _, b := range page {
			if err := fn(b.body); err != nil {
				return err
			}
			after = b.ord
		}
		if len(page) < stagePageRows {
			return nil
		}
	}
}

// readRowPage reads up to stagePageRows elements of kind after place after.
func (st *StagedExport) readRowPage(ctx context.Context, kind stageKind, after int) (page []stagedBody, err error) {
	rows, queryErr := st.db.QueryContext(ctx, stagedPageSQL, int(kind), after, stagePageRows)
	if queryErr != nil {
		return nil, fmt.Errorf("read staged %s: %w", kind, queryErr)
	}
	defer func() { err = afterClose(rows.Close(), "staged "+kind.String(), err) }()
	for rows.Next() {
		var b stagedBody
		if scanErr := rows.Scan(&b.ord, &b.body); scanErr != nil {
			return nil, fmt.Errorf("scan staged %s: %w", kind, scanErr)
		}
		page = append(page, b)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("read staged %s: %w", kind, rowsErr)
	}
	return page, nil
}

// decodeStaged decodes one staged element of the named kind.
func decodeStaged[T any](body []byte, what string) (T, error) {
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		return v, fmt.Errorf("decode staged %s: %w", what, err)
	}
	return v, nil
}

// validateTimes is validateExportTimes on the staged rows: the nodes, the
// dependencies, then the agents and sessions of the header.
func (st *StagedExport) validateTimes(ctx context.Context) error {
	err := st.eachStagedNode(ctx, st.db, func(_ int, n *exportNode) error { return validateNodeTimes(n) })
	if err != nil {
		return err
	}
	err = st.eachStagedRow(ctx, stageDeps, func(body []byte) error {
		d, decodeErr := decodeStaged[exportDep](body, "dependency")
		if decodeErr != nil {
			return decodeErr
		}
		return validateDepTime(d)
	})
	if err != nil {
		return err
	}
	return validateAgentSessionTimes(st.Header.Agents, st.Header.Sessions)
}

// validateHistory is validateExportHistory on the staged rows: each node's own
// entries (recording the history key of every node on the way), then the
// top-level entries, none of which may name a task the file holds.
func (st *StagedExport) validateHistory(ctx context.Context) error {
	err := st.eachStagedNode(ctx, st.db, func(_ int, n *exportNode) error {
		if _, err := st.db.ExecContext(ctx, stagedKeyAddSQL, taskHistoryKey(n)); err != nil {
			return fmt.Errorf("record staged history key: %w", err)
		}
		return checkNodeHistory(n)
	})
	if err != nil {
		return err
	}
	return st.eachStagedRow(ctx, stageHistory, func(body []byte) error {
		e, err := decodeStaged[exportHistoryEntry](body, "history entry")
		if err != nil {
			return err
		}
		var one int
		err = st.db.QueryRowContext(ctx, stagedKeyHasSQL, e.TaskUID).Scan(&one)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("look up staged history key: %w", err)
		}
		return checkOrphanHistory(e, err == nil)
	})
}
