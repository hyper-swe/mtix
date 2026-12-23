// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// Package sqlite implements the Store interface using pure Go SQLite
// via modernc.org/sqlite per NFR-2.1 and ADR-001.
package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	// Pure Go SQLite driver — no CGO (NFR-4.7).
	_ "modernc.org/sqlite"

	"github.com/hyper-swe/mtix/internal/model"
)

// resolveDBPath returns a file path for the SQLite database.
// If path is an existing directory, it appends "mtix.db".
// Otherwise it returns path unchanged (assumed to be a file path).
func resolveDBPath(path string) string {
	info, err := os.Stat(path)
	if err == nil && info.IsDir() {
		return filepath.Join(path, "mtix.db")
	}
	return path
}

// Store implements store.Store using SQLite with WAL mode.
// It uses separate read and write connection pools per NFR-2.1.
type Store struct {
	decisions       decisionMaintenance
	writeDB         *sql.DB
	rollbackWriter  RollbackWriterFunc // nil in production; a test seam for the post-commit-failure rollback (MTIX-198)
	readDB          *readPool          // the one choke point for reader-pool reads (MTIX-250)
	logger          *slog.Logger
	vcReported      atomic.Bool // this Store has seen the vector-clock prune notice issued (MTIX-95.16)
	clock           func() time.Time
	waitClock       func() time.Time              // wall clock for the inbox wait deadline; nil uses the system clock (MTIX-245)
	waitFloor       time.Duration                 // idle safety-read floor of InboxWait; 0 uses inboxWaitSafetyFloor (MTIX-328)
	onWaitRead      func()                        // test seam: called per parked InboxWait query (MTIX-328)
	onWaitTick      func(time.Duration)           // test seam: called with every tick the park sets on its ticker (MTIX-339)
	tokenStat       tokenStatFunc                 // test seam: the stat of the inbox change token; nil uses os.Stat (MTIX-328)
	waitMono        func() time.Time              // monotonic clock for the inbox wait deadline; nil uses time.Now (MTIX-245)
	waitSeq         atomic.Int64                  // per-process token that gives each inbox wait its own waiter row (MTIX-112.3)
	startTimeFn     func(pid int) (string, error) // process start-time reader for waiter liveness; nil uses procinfo.StartTime (MTIX-112.3)
	history         sync.Map                      // *sql.Tx -> *historyTracker for the open recording transactions
	encodePayloadFn payloadEncoder                // fixed per Store before concurrent use

	// afterExportBoardRead is a nil-by-default test observer, set only before
	// an isolated synchronous export; concurrent writers never access it.
	afterExportBoardRead func()

	// Durability state per NFR-2.8.
	dbDir        string     // directory holding the DB, for free-space checks
	minFreeBytes uint64     // write pre-flight floor; 0 disables
	failMu       sync.Mutex // guards failCause
	failCause    error      // first fatal storage error; latches fail-stop

	// Filesystem-safety posture (MTIX-58). On an unsafe (FUSE/network) FS the
	// store opens READ-ONLY: writeRefused makes every write return
	// writeRefusedError, and writeDB/readDB share one read-only connection.
	writeRefused bool
	fsType       string
	dbPath       string

	// onCommit callbacks run, in registration order, after every successfully
	// committed write transaction. It is the choke point that lets long-running
	// interfaces (MCP server, HTTP serve) keep the tasks.json mirror current per
	// FR-15.3 — the CLI's PostRun export never fires inside a long-lived process
	// — and (MTIX-53) dispatch hooks host-side. Registered once during wiring,
	// before any traffic, so the slice needs no lock.
	onCommit []func()

	// historyExport reports whether exports carry task history (config key
	// history.export, default off; MTIX-95.31.19.5). Nil means off. It is
	// called once per export, so a changed setting applies to the next export
	// (the config service re-reads the file for it).
	historyExport func() bool

	// historyLimit returns the history.max_entries_per_task limit (0 = unset,
	// nothing is trimmed; MTIX-95.31.19.4). Nil means unset. It is called once
	// per write that records history.
	historyLimit func() int

	// progressWeighted reports the progress.weighted switch (FR-5.8). Nil means off.
	progressWeighted func() bool

	// writerVersion is the mtix version recorded as the last writer of an
	// export that carries history.
	writerVersion string

	// decisionIndexSpan, when set (tests only), opens a span around each
	// decision-index write and returns its stop (MTIX-219.12). The test
	// supplies the clock, so the store reads none.
	decisionIndexSpan func() (stop func())
}

// New creates a new Store with the given database path.
// If dbPath is a directory, the database file is created as mtix.db inside it.
// It opens separate read and write connections, enables WAL mode,
// foreign keys, and sets busy timeout per NFR-2.1.
//
// Per NFR-2.8 the file is validated for truncation BEFORE the first
// connection is opened (opening a torn database can reset the WAL that
// would otherwise repair it), and quick_check runs before any write.
func New(dbPath string, logger *slog.Logger) (*Store, error) {
	return NewWithDecisionTransports(dbPath, logger, nil)
}

// newWithRetry is New with an injected open-retry policy (MTIX-147).
func newWithRetry(dbPath string, logger *slog.Logger, rt openRetry) (*Store, error) {
	return openStore(dbPath, logger, rt, nil)
}

func openStore(dbPath string, logger *slog.Logger, rt openRetry, configured DecisionTransports, diagnose ...bool) (*Store, error) {
	// Every open logs, so a Store never holds a nil logger (MTIX-219).
	if logger == nil {
		logger = slog.Default()
	}
	dbPath = resolveDBPath(dbPath)
	if err := guardEmptyDatabaseWAL(dbPath); err != nil {
		return nil, err
	}
	ctx := context.Background()

	// Filesystem-safety preflight (MTIX-54/58): on a FUSE/network filesystem
	// where SQLite WAL corrupts, open READ-ONLY and refuse every write — no
	// override. Reads / recover / export still work. Runs before any connection.
	writeRefused, fsType := preflightFilesystem(dbPath, logger)

	if integrityChecksSkipped() {
		// Recovery escape hatch: verify/backup/export must be able to
		// reach a damaged database, or the recovery runbook is a dead
		// end. Loud by design — this must never run unnoticed.
		logger.Error("DANGER: open-time integrity checks bypassed (" +
			skipIntegrityCheckEnv + "=1); recovery use only — data correctness is not guaranteed")
	} else if err := validateDBFile(dbPath); err != nil {
		return nil, err
	}

	if writeRefused {
		return openReadOnlyStore(ctx, dbPath, logger, rt, fsType)
	}

	writeDB, err := openCheckedWriter(ctx, dbPath, logger, rt)
	if err != nil {
		return nil, err
	}

	readDB, err := openDBWith(ctx, dbPath, false, false, rt)
	if err != nil {
		if closeErr := writeDB.Close(); closeErr != nil {
			logger.Error("failed to close write db after read db open failure",
				slog.Any("error", closeErr))
		}
		return nil, fmt.Errorf("open read db %s: %w", dbPath, err)
	}

	s := &Store{
		decisions:    decisionMaintenance{transports: configured},
		writeDB:      writeDB,
		readDB:       newReadPool(readDB),
		logger:       logger,
		clock:        func() time.Time { return time.Now().UTC() },
		dbDir:        filepath.Dir(dbPath),
		minFreeBytes: minFreeBytes(),
		dbPath:       dbPath,
		fsType:       fsType,
	}
	s.decisions.diagnose = len(diagnose) > 0 && diagnose[0]

	// init is idempotent; a concurrent first open can change the schema under
	// it (SQLITE_SCHEMA) or hold the write lock, so retry transient errors.
	if err := retryTransient(ctx, rt, rt.step(stageInit, func() error { return s.init(ctx) })); err != nil {
		if closeErr := s.Close(); closeErr != nil {
			logger.Error("failed to close store after init failure",
				slog.Any("error", closeErr))
		}
		return nil, fmt.Errorf("init store: %w", err)
	}

	s.decisions.ready = true
	if !s.decisions.diagnose {
		s.indexDecisionGap(ctx)
	}
	return s, nil
}

// openDB creates a database connection with appropriate settings.
// Writer connections use BEGIN IMMEDIATE via _txlock=immediate DSN parameter,
// ensuring busy_timeout is always applied (BEGIN DEFERRED bypasses it on
// lock upgrade). Both read and write connections set busy_timeout = 5000ms
// to prevent immediate failures during concurrent access.
func openDB(ctx context.Context, path string, isWriter, readOnly bool) (*sql.DB, error) {
	return openDBWith(ctx, path, isWriter, readOnly, defaultOpenRetry())
}

// openDBWith is openDB with an injected retry policy. Switching a brand-new
// file to WAL needs a lock that concurrent first opens contend for, so each
// pragma runs under retryTransient (MTIX-147).
func openDBWith(ctx context.Context, path string, isWriter, readOnly bool, rt openRetry) (*sql.DB, error) {
	var params []string
	switch {
	case readOnly:
		// MTIX-58: read-only open for the unsafe-FS store. query_only(1) is applied
		// to EVERY pooled connection by modernc, so any write on this handle is
		// rejected ("attempt to write a readonly database") — the belt-and-suspenders
		// under preflightWrite's refusal, covering direct writeDB.Exec paths too.
		// mode=ro makes the driver itself refuse a missing file instead of
		// creating an empty one, with no stat-then-open window (MTIX-112.2.4).
		params = readOnlyDSNParams()
	case isWriter:
		params = []string{"_txlock=immediate" + writerConnPragmas}
	}

	// Both pools need the shield: reads inside write transactions and direct
	// writer queries have the same cancellation exposure (MTIX-250, MTIX-261).
	db, err := openShieldedSQLite(path, params...)
	if err != nil {
		return nil, err
	}

	// PRAGMA foreign_keys = ON and busy_timeout on ALL connections
	// (NFR-2.1); busy_timeout prevents immediate SQLITE_BUSY failures
	// during concurrent access from multiple processes or agents.
	pragmas := []pragma{
		{"PRAGMA foreign_keys = ON", "enable foreign keys"},
		{"PRAGMA busy_timeout = 5000", "set busy_timeout"},
	}

	if readOnly {
		// Single connection keeps the ExecContext pragmas consistent; query_only
		// (set in the DSN, above) already blocks writes on every connection.
		db.SetMaxOpenConns(1)
	}

	if isWriter && !readOnly {
		// Serialized writes — one connection (NFR-2.1).
		db.SetMaxOpenConns(1)

		pragmas = append(pragmas,
			// WAL mode for concurrent readers (NFR-2.1).
			pragma{"PRAGMA journal_mode = WAL", "enable WAL"},
			// synchronous = FULL, set EXPLICITLY per NFR-2.8 / ADR-001 §9.
			// modernc.org/sqlite happens to default to FULL, but the
			// durability posture of the canonical store must never depend
			// on a driver default. FULL fsyncs the WAL on every commit;
			// NORMAL would trade that for speed and may lose the most
			// recent commits on power failure.
			pragma{"PRAGMA synchronous = FULL", "set synchronous"},
			// Explicit autocheckpoint threshold (the SQLite default,
			// pinned per NFR-2.8 so backfill volume — and therefore the
			// free-space pre-flight floor — is a known quantity).
			pragma{"PRAGMA wal_autocheckpoint = 1000", "set wal_autocheckpoint"},
		)
	}

	if err := applyPragmas(ctx, db, path, pragmas, rt); err != nil {
		return nil, err
	}

	return db, nil
}

// init creates the database schema if it doesn't exist and runs any
// needed forward migrations. Refuses to start if the database was created
// by a newer schema version per NFR-2.6.
//
// Dispatch order (within one transaction per migration step so a crash
// leaves the DB at a known version, never half-migrated):
//  1. Read existing meta.schema_version (0 = fresh DB / no meta table yet).
//  2. If existing == 1: run migrateV1ToV2SQL (drops legacy sync_events).
//  3. Run schemaSQL (idempotent CREATE IF NOT EXISTS for every table;
//     INSERT OR IGNORE for every meta key).
//  4. UPDATE meta.schema_version to current schemaVersion if it had been
//     at an older version. INSERT OR IGNORE in step 3 only sets the row
//     for fresh DBs; an existing v1 row needs an explicit bump.
//  5. Refuse if existing > schemaVersion.
func (s *Store) init(ctx context.Context) error {
	existingVersion, err := s.readExistingSchemaVersion(ctx)
	if err != nil {
		return err
	}

	if existingVersion > schemaVersion {
		return fmt.Errorf(
			"database schema version %d is newer than supported version %d: %w",
			existingVersion, schemaVersion, model.ErrConflict,
		)
	}

	if existingVersion == 1 {
		if _, err := s.writeDB.ExecContext(ctx, migrateV1ToV2SQL); err != nil {
			return fmt.Errorf("migrate v1 -> v2 (drop legacy sync_events): %w", err)
		}
		s.logger.Info("schema_migrated",
			"event", "schema_migrated",
			"from_version", 1,
			"to_version", 2,
			"dropped_tables", "sync_events_v1",
		)
	}

	// v2 -> v3 (MTIX-30.1 / ADR-003 §2, §7 Phase 0): add nodes.uid to an
	// existing table BEFORE schemaSQL creates idx_nodes_uid on it.
	if err := s.addUIDColumnPreV3(ctx, existingVersion); err != nil {
		return err
	}

	// v3 -> v4 (MTIX-30.6 / ADR-003 §3, §7 Phase 3): add sync_events.uid to
	// an existing table BEFORE schemaSQL creates idx_sync_events_uid on it.
	if err := s.addSyncEventUIDColumnPreV4(ctx, existingVersion); err != nil {
		return err
	}

	if err := s.createSchema(ctx); err != nil {
		return err
	}

	// Unique uid index (MTIX-95.31.8), before the backfill mints uids.
	if err := s.ensureUniqueUIDIndex(ctx); err != nil {
		return err
	}

	// Deterministic UID backfill for pre-v3 rows, then a backfill uid for
	// any node still without one (after schemaSQL so the uid index exists;
	// idempotent — only fills empty uids; MTIX-95.31.9).
	if err := s.backfillUIDsOnOpen(ctx, existingVersion); err != nil {
		return err
	}

	if existingVersion > 0 && existingVersion < schemaVersion {
		_, err := s.writeDB.ExecContext(ctx,
			`UPDATE meta SET value = ? WHERE key = 'schema_version'`,
			fmt.Sprintf("%d", schemaVersion),
		)
		if err != nil {
			return fmt.Errorf("update schema_version after migration: %w", err)
		}
	}

	return s.initializeDecisions(ctx)
}

// readExistingSchemaVersion returns the meta.schema_version recorded in
// the DB before init runs. Returns 0 if the meta table or the row is
// absent (fresh DB).
func (s *Store) readExistingSchemaVersion(ctx context.Context) (int, error) {
	// Probe for the meta table first; querying a missing table errors.
	var tableName string
	err := s.readDB.QueryRowContext(ctx,
		`SELECT name FROM sqlite_master WHERE type='table' AND name='meta'`,
	).Scan(&tableName)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("probe meta table: %w", err)
	}

	var versionStr string
	err = s.readDB.QueryRowContext(ctx,
		`SELECT value FROM meta WHERE key = 'schema_version'`,
	).Scan(&versionStr)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}

	var version int
	if _, err := fmt.Sscanf(versionStr, "%d", &version); err != nil {
		return 0, fmt.Errorf("parse schema version %q: %w", versionStr, err)
	}
	return version, nil
}

// SetClock overrides the clock function used by the store.
// It controls local writes and sync replay apply timestamps. Event timestamps
// and ordering retain their original meaning. A nil clock restores time.Now.
// Call once before using the store; changing it concurrently is not safe.
func (s *Store) SetClock(clock func() time.Time) {
	s.clock = clockOrDefault(clock)
}

// Close closes both the read and write database connections.
func (s *Store) Close() error {
	var firstErr error

	if err := s.writeDB.Close(); err != nil {
		firstErr = fmt.Errorf("close write db: %w", err)
	}

	// A read-only store (MTIX-58) shares one connection for both roles; don't
	// double-close it.
	if !s.readDB.shares(s.writeDB) {
		if err := s.readDB.Close(); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("close read db: %w", err)
			}
		}
	}

	return firstErr
}

// NextSequence atomically increments and returns the next sequence per FR-2.7.
// Uses INSERT ... ON CONFLICT DO UPDATE SET value = value + 1 RETURNING value
// for atomic, collision-free sequence generation.
// Key format: '{project}:{parent_dotpath}' (e.g., 'PROJ:', 'PROJ:PROJ-42.1').
//
// When a node already holds the number the counter reaches, the counter
// fell behind the nodes; NextSequence then moves it past the highest number
// under the parent, once, and returns that number (skipTakenSequence,
// MTIX-95.38), so a local create does not fail with "already exists". A
// counter at maxSequence or past it has no number left: NextSequence fails
// with an error naming the limit and leaves the counter unchanged.
//
// These writes run outside WithTx, so they carry their own NFR-2.8 guards:
// free-space pre-flight before, fail-stop classification after.
func (s *Store) NextSequence(ctx context.Context, key string) (int, error) {
	if err := s.preflightWrite(); err != nil {
		return 0, err
	}

	value, err := nextSequenceQuery(ctx, s.writeDB, key)
	return value, s.classifyWriteError(err)
}

// UpdateProgress sets the progress value for a node.
func (s *Store) UpdateProgress(ctx context.Context, id string, progress float64) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx,
			`UPDATE nodes SET progress = ?, updated_at = ?
			 WHERE id = ? AND deleted_at IS NULL`,
			progress, time.Now().UTC().Format(time.RFC3339), id,
		)
		if err != nil {
			return fmt.Errorf("update progress for %s: %w", id, err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("check rows affected: %w", err)
		}
		if affected == 0 {
			return fmt.Errorf("node %s: %w", id, model.ErrNotFound)
		}
		return nil
	})
}

// clockOrDefault preserves default time for existing free mutation callers.
func clockOrDefault(clocks ...func() time.Time) func() time.Time {
	if len(clocks) > 0 && clocks[0] != nil {
		return clocks[0]
	}
	return time.Now
}

// openReadOnlyStore opens the read-only store used on an unsafe filesystem
// (MTIX-58): reads/recover/query work; every write returns writeRefusedError
// (via preflightWrite). One shared read-only connection serves both roles. No
// init: init writes schema, and creating a store on an unsafe FS is impossible.
func openReadOnlyStore(ctx context.Context, dbPath string, logger *slog.Logger,
	rt openRetry, fsType string) (*Store, error) {
	roDB, err := openDBWith(ctx, dbPath, false, true, rt)
	if err != nil {
		return nil, explainOpenError(fmt.Errorf("open read-only db %s: %w", dbPath, err), dbPath)
	}
	if checkErr := integrityCheckOnOpenWith(ctx, roDB, dbPath, rt); checkErr != nil {
		if closeErr := roDB.Close(); closeErr != nil {
			logger.Error("failed to close read-only db after integrity failure", slog.Any("error", closeErr))
		}
		return nil, checkErr
	}
	s := &Store{
		writeDB:      roDB,
		readDB:       newReadPool(roDB),
		logger:       logger,
		clock:        func() time.Time { return time.Now().UTC() },
		dbDir:        filepath.Dir(dbPath),
		minFreeBytes: minFreeBytes(),
		writeRefused: true,
		fsType:       fsType,
		dbPath:       dbPath,
	}
	s.markDecisionIndexBehind(ctx)
	return s, nil
}

// storeClock returns the store's injected clock so write helpers that hold only
// a historyToucher stamp the events they emit with it (MTIX-112.17.16.13;
// ADR-006 I1). A nil Store, or one with no clock set, yields the process clock.
func (s *Store) storeClock() func() time.Time {
	if s == nil {
		return clockOrDefault()
	}
	return clockOrDefault(s.clock)
}
