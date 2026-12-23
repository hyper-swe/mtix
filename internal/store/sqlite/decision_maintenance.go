// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
)

// Version 2 added journal rewrite tracking. Version 3 also installs its triggers
// in stores that an earlier build left without them. Rebuild older projections
// once since changes made before those triggers existed left no witness.
const decisionProjectorVersion = 3

// DecisionTransports reports the live configuration, including transports
// that have not delivered their first event yet.
type DecisionTransports func() (hub, relay bool, err error)

type decisionMaintenance struct {
	ready      bool // set after schema initialization, before the store is published
	transports DecisionTransports
	rebuilding atomic.Bool
	pending    atomic.Bool // installed index had work when this store opened
	diagnose   bool        // set before init: the open adds no proof table
	proofsOwed atomic.Bool // the first committed write adds the proof table
}

// NewWithDecisionTransports supplies board configuration before the open-time
// identity check (ADR-008 section 3.3, baseline rules).
func NewWithDecisionTransports(path string, logger *slog.Logger, configured DecisionTransports) (*Store, error) {
	return openStore(path, logger, defaultOpenRetry(), configured)
}

func (s *Store) initializeDecisions(ctx context.Context) error {
	return s.withSchemaTx(ctx, func(tx *sql.Tx) error {
		work, err := decisionJournalWork(ctx, tx)
		s.decisions.pending.Store(work == decisionRebuild || work == decisionScan)
		if err != nil {
			return err
		}
		if s.decisions.diagnose {
			return s.deferDecisionProofTable(ctx, tx)
		}
		return addDecisionProofTable(ctx, tx)
	})
}

// deferDecisionProofTable notes that an installed index has no proof table, so
// that a diagnose-only open changes nothing and the first write adds it.
func (s *Store) deferDecisionProofTable(ctx context.Context, tx *sql.Tx) error {
	installed, err := tableExists(ctx, tx, "decision_index_meta")
	if err != nil || !installed {
		return err
	}
	present, err := tableExists(ctx, tx, "decision_local_proofs")
	if err != nil {
		return err
	}
	s.decisions.proofsOwed.Store(!present)
	return nil
}

type decisionWork int

const (
	decisionCurrent decisionWork = iota
	decisionScan
	decisionRebuild
	decisionInstall
)

// decisionJournalWork caches the identity probe on the physical writer. TEMP
// state survives own commits, rolls back with failed writes and is absent on
// a replacement connection. On open only this connection-local state changes.
func decisionJournalWork(ctx context.Context, tx *sql.Tx) (decisionWork, error) {
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE IF NOT EXISTS decision_checked(id INTEGER PRIMARY KEY, version INTEGER, work INTEGER)`); err != nil {
		return 0, fmt.Errorf("initialize decision writer witness: %w", err)
	}
	var version int64
	var cached sql.NullInt64
	// A changed version invalidates any inspection of the previous snapshot.
	if err := tx.QueryRowContext(ctx, `SELECT data_version,(SELECT work FROM temp.decision_checked WHERE id=1 AND version=data_version) FROM pragma_data_version`).Scan(&version, &cached); err != nil {
		return 0, fmt.Errorf("sample decision writer data version: %w", err)
	}
	if cached.Valid {
		return decisionWork(cached.Int64), nil
	}
	work, err := inspectDecisionJournal(ctx, tx)
	if err != nil {
		return 0, err
	}
	// Retain pending repair until the first successful write consumes it.
	if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO temp.decision_checked VALUES(1,?,?)", version, work); err != nil {
		return work, fmt.Errorf("record decision writer witness: %w", err)
	}
	return work, nil
}

func inspectDecisionJournal(ctx context.Context, tx *sql.Tx) (decisionWork, error) {
	installed, err := tableExists(ctx, tx, "decision_index_meta")
	if err != nil {
		return 0, err
	}
	if !installed {
		return decisionInstall, nil
	}
	var stale, gap bool
	// Probe both the watermark and the indexed identities in one snapshot.
	if err := tx.QueryRowContext(ctx, `SELECT projector_version<>? OR
    (watermark_rowid<>0 AND NOT EXISTS(SELECT 1 FROM sync_events WHERE rowid=m.watermark_rowid AND event_id=m.watermark_event_id))
    OR EXISTS(SELECT 1 FROM decision_events d WHERE NOT EXISTS(SELECT 1 FROM sync_events e WHERE e.event_id=d.event_id)),
    EXISTS(SELECT 1 FROM sync_events WHERE rowid>m.watermark_rowid)
    FROM decision_index_meta m WHERE id=1`, decisionProjectorVersion).Scan(&stale, &gap); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// A missing identity row (A12 rename invalidation) is the rebuild signal.
			return decisionRebuild, nil
		}
		return 0, fmt.Errorf("check decision index identity: %w", err)
	}
	if stale {
		return decisionRebuild, nil
	}
	if gap {
		return decisionScan, nil
	}
	return decisionCurrent, nil
}

func (s *Store) maintainDecisions(ctx context.Context, tx *sql.Tx, write func(*sql.Tx) error) error {
	if !s.decisions.ready {
		return write(tx)
	}
	work, probeErr := decisionJournalWork(ctx, tx)
	if probeErr != nil {
		// Give the caller the same journal snapshot and preserve its own error.
		// A successful operation still rolls back with the failed probe.
		if err := write(tx); err != nil {
			return err
		}
		return probeErr
	}
	if s.decisions.proofsOwed.Load() {
		// Before the decision work: a rebuild requires the table.
		if err := addDecisionProofTable(ctx, tx); err != nil {
			return err
		}
	}
	stop := s.decisionSpan()
	start, err := s.prepareDecisionWrite(ctx, tx, work)
	stop()
	if err != nil {
		return err
	}
	if err := write(tx); err != nil {
		return err
	}
	if !start.Valid {
		return nil
	}
	stop = s.decisionSpan()
	defer stop()
	return s.localDecisionBaseline(ctx, tx, start.Int64)
}

// installDecisions creates what is missing of the decision tables. A rebuild
// never creates the proof table: on an installed index it was made at the open,
// so its absence is a loss, and the DDL would hide it.
func installDecisions(ctx context.Context, tx *sql.Tx, work decisionWork) error {
	if work == decisionRebuild {
		if err := requireDecisionProofs(ctx, tx); err != nil {
			return err
		}
	}
	// An older store can lack the rewrite triggers. Every statement keeps what
	// exists, so a present identity row keeps its version until the rebuild.
	// The identity row may have been invalidated; this restores it.
	if _, err := tx.ExecContext(ctx, decisionDDL); err != nil {
		return fmt.Errorf("create decision tables: %w", err)
	}
	return nil
}

func (s *Store) prepareDecisionWrite(ctx context.Context, tx *sql.Tx, work decisionWork) (sql.NullInt64, error) {
	var start sql.NullInt64
	var err error
	if work == decisionInstall || work == decisionRebuild {
		if installErr := installDecisions(ctx, tx, work); installErr != nil {
			return start, installErr
		}
	}
	// A successful nonempty scan may establish the local-only baseline.
	if err = tx.QueryRowContext(ctx, `SELECT CASE WHEN baseline_at IS NULL THEN watermark_rowid END
        FROM decision_local_meta JOIN decision_index_meta USING(id) WHERE id=1`).Scan(&start); err != nil {
		return start, fmt.Errorf("read decision scan position: %w", err)
	}
	switch work {
	case decisionCurrent:
		return start, nil
	case decisionRebuild:
		err = s.rebuildDecisions(ctx, tx)
	default:
		err = scanDecisions(ctx, tx, s.storeClock(), "")
	}
	if err != nil {
		return start, err
	}
	// Consume the pending work in the same transaction as its effects.
	if _, err := tx.ExecContext(ctx, "UPDATE temp.decision_checked SET work=? WHERE id=1", decisionCurrent); err != nil {
		return start, fmt.Errorf("consume decision work: %w", err)
	}
	return start, nil
}

func (s *Store) rebuildDecisions(ctx context.Context, tx *sql.Tx) error {
	s.decisions.rebuilding.Store(true)
	// Discard derived rows only. All replica observations and acknowledgements survive.
	_, err := tx.ExecContext(ctx, `DELETE FROM decision_ticket_refs;
	-- Clear derived cards.
	DELETE FROM decision_index;
	-- Clear the event identity map.
	DELETE FROM decision_events;
	-- Restart the scan and record the new projector version.
	INSERT INTO decision_index_meta(id,watermark_rowid,projector_version,rebuilt_at) VALUES(1,0,?,?)
	ON CONFLICT(id) DO UPDATE SET watermark_rowid=0,watermark_event_id=NULL,
	projector_version=excluded.projector_version,rebuilt_at=excluded.rebuilt_at`, decisionProjectorVersion, decisionTime(s.storeClock()()))
	if err != nil {
		return fmt.Errorf("reset decision projection: %w", err)
	}
	return scanDecisions(ctx, tx, s.storeClock(), "")
}

// ReindexDecisions atomically rebuilds on the board's writer connection
// (ADR-008 section 3.3, full rebuild in one transaction).
func (s *Store) ReindexDecisions(ctx context.Context) error {
	return s.withLocalTx(ctx, func(tx *sql.Tx) error {
		if err := requireDecisionProofs(ctx, tx); err != nil {
			return err
		}
		return s.rebuildDecisions(ctx, tx)
	})
}

// DecisionTicket resolves the current ticket and reports whether the previous
// committed snapshot is being served while the writer rebuilds (ADR-008
// section 3.3, no mutable journal fields in the index).
func (s *Store) DecisionTicket(ctx context.Context, id string) (uid, path string, rebuilding bool, err error) {
	rebuilding = s.decisions.pending.Load() || s.decisions.rebuilding.Load()
	// Resolve mutable identity by the immutable request event ID.
	err = s.readDB.QueryRowContext(ctx, `SELECT coalesce(e.uid,''),e.node_id
		FROM decision_index i JOIN sync_events e ON e.event_id=i.decision_id WHERE i.decision_id=?`, id).Scan(&uid, &path)
	if err != nil && !errors.Is(err, sql.ErrNoRows) && s.decisionSchemaMissing(ctx) {
		err = sql.ErrNoRows
	}
	if err != nil {
		err = fmt.Errorf("resolve current decision ticket: %w", err)
	}
	return
}

func (s *Store) localDecisionBaseline(ctx context.Context, tx *sql.Tx, start int64) error {
	var eligible bool
	// Only the first nonempty scan on a board with no established baseline qualifies.
	if err := tx.QueryRowContext(ctx, `SELECT baseline_at IS NULL AND watermark_rowid<>0 AND (watermark_rowid<>? OR ?) FROM decision_local_meta JOIN decision_index_meta USING(id) WHERE id=1`, start, s.decisions.rebuilding.Load()).Scan(&eligible); err != nil || !eligible {
		if errors.Is(err, sql.ErrNoRows) {
			// A write removed identity row 1 (rename invalidation): no baseline, rebuild pending.
			return nil
		}
		if err != nil {
			return fmt.Errorf("read decision baseline eligibility: %w", err)
		}
		return nil
	}
	synced, err := syncedWithHub(ctx, tx)
	if err != nil {
		return fmt.Errorf("check hub sync evidence: %w", err)
	}
	if synced {
		return nil
	}
	if s.decisions.transports != nil {
		hub, relay, err := s.decisions.transports()
		if err != nil {
			return fmt.Errorf("read decision transports: %w", err)
		}
		if hub || relay {
			return nil
		}
	}
	return s.CompleteDecisionCatchUpTx(ctx, tx)
}

// CompleteDecisionCatchUpTx marks completion with the durable final cursor
// (ADR-008 section 3.3, baseline_at is set once).
func (s *Store) CompleteDecisionCatchUpTx(ctx context.Context, tx *sql.Tx) error {
	defer s.decisionSpan()()
	// Fill the singleton exactly once, including an empty completed catch-up.
	if _, err := tx.ExecContext(ctx, `UPDATE decision_local_meta SET baseline_at=? WHERE id=1 AND baseline_at IS NULL`, decisionTime(s.storeClock()())); err != nil {
		return fmt.Errorf("set decision baseline: %w", err)
	}
	return nil
}

// CompleteDecisionCatchUp marks a completed pull, or an empty relay-only poll
// (ADR-008 section 3.3, first-seen and baseline).
func (s *Store) CompleteDecisionCatchUp(ctx context.Context, relay bool) error {
	if relay {
		var complete bool
		// An already completed drain needs just one read on the reader pool.
		err := s.readDB.QueryRowContext(ctx, "SELECT baseline_at IS NOT NULL FROM decision_local_meta WHERE id=1").Scan(&complete)
		if err != nil && !s.decisionSchemaMissing(ctx) {
			return fmt.Errorf("read decision baseline: %w", err)
		}
		if complete {
			return nil
		}
	}
	if relay && s.decisions.transports != nil {
		hub, _, err := s.decisions.transports()
		if err != nil || hub {
			return err
		}
	}
	return s.withLocalTx(ctx, func(tx *sql.Tx) error { return s.CompleteDecisionCatchUpTx(ctx, tx) })
}

// DecisionSeenAfterBaseline reports whether an event satisfies the local
// arrival-time condition for a closure flag. Unseen events and an unset
// baseline both leave the closure unflagged (ADR-008 sections 3.3 and 5.5).
func (s *Store) DecisionSeenAfterBaseline(ctx context.Context, eventID string) (bool, error) {
	var after bool
	// EXISTS excludes absent events and SQL NULL excludes an unset baseline.
	err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM decision_first_seen e
		CROSS JOIN decision_local_meta m WHERE e.event_id=? AND m.id=1 AND e.seen_at>m.baseline_at)`, eventID).Scan(&after)
	if err != nil {
		if s.decisionSchemaMissing(ctx) {
			return false, nil
		}
		return false, fmt.Errorf("read decision arrival relative to baseline: %w", err)
	}
	return after, nil
}

// A released board has an empty decision snapshot until its first write.
// Consult the catalog only after a read fails, preserving other read errors.
func (s *Store) decisionSchemaMissing(ctx context.Context) bool {
	installed, err := tableExists(ctx, s.readDB, "decision_index_meta")
	return err == nil && !installed
}
