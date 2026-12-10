// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/sync/clock"
)

// Sync event emission per FR-18.3 / SYNC-DESIGN section 3 / MTIX-15.2.3.
//
// Every store mutation that writes the nodes table calls emitEvent inside
// the same SQLite transaction. The sync_events row commits or rolls back
// atomically with the underlying mutation — no orphan events possible.
// The atomicity property is exercised by the chaos test in this file.

// authorIDFallback is the conservative default when a mutation's author
// argument is empty or does not match the FR-18.7 grammar. The hub
// validator in MTIX-15.3 enforces the same regex; using a known-good
// fallback keeps us inside that contract.
const authorIDFallback = "cli"

// AuthorIDEnv is the per-process author identity override (MTIX-24). Set once in
// an agent's bootstrap, it gives each same-machine agent a distinct author so
// their concurrent edits are vector-clock-Concurrent and the hub records a
// sync_conflicts row. Read per emit (like MTIX_HOOK_ORIGIN) so the override
// holds per process even if two agents were pointed at one .mtix.
const AuthorIDEnv = "MTIX_AUTHOR_ID"

// authorIDSafePattern is the FR-18.7 grammar duplicated locally to avoid
// a model package round-trip per emit. Kept in sync with
// model.authorIDPattern; the unit tests assert equivalence.
var authorIDSafePattern = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// emitParams collects what every mutation must pass to emitEvent.
// Project and Author come from the mutation; OpType + Payload are op-specific.
type emitParams struct {
	NodeID      string
	ProjectCode string
	OpType      model.OpType
	Author      string
	Payload     json.RawMessage
	WallClockTS int64
	// Clock supplies WallClockTS when it is zero. Callers pass the store's
	// injected clock (FR-18.9, ADR-006 I1); nil reads the process clock.
	Clock func() time.Time
	// Only a repair of a legacy winner preserves the historical payload.
	LegacyWorkflowPayload bool
	// EventID, when set, is used as the event id instead of generating a
	// fresh one. create_node passes the id it pre-generated so the node's
	// uid can equal its create-event id (ADR-003 §2 / MTIX-30.1). Empty
	// for all other ops, which generate their own.
	EventID string
}

// emitEvent inserts one sync_events row inside the caller's transaction.
// MUST be called from inside an open *sql.Tx — the atomic-with-mutation
// property hinges on it. Returns model.ErrInvalidInput on validation
// failure (callers should not hide these — a buggy emitter is worse than
// a missing event). Returns model.ErrSyncQueueFull if the local queue
// has reached the configured cap. An event whose payload is over the sync
// wire cap is still written, and reported to the context's PayloadWarnings
// collector, if any (afterEmit, warnOversizedPayload, MTIX-95.12).
func emitEvent(ctx context.Context, tx *sql.Tx, p emitParams) error {
	if err := enforceQueueLimit(ctx, tx); err != nil {
		return err
	}
	p, err := prepareEmittedPayload(ctx, tx, p)
	if err != nil {
		return err
	}

	authorID := sanitizeAuthorID(resolveEmitAuthor(ctx, tx, p.Author))
	projectPrefix := projectPrefixFromNodeID(p.NodeID)
	if projectPrefix == "" && p.ProjectCode != "" {
		projectPrefix = p.ProjectCode
	}

	machineHash, lamport, vc, err := emitClocks(ctx, tx, authorID)
	if err != nil {
		return fmt.Errorf("emit %s: %w", p.OpType, err)
	}

	wallTS := p.WallClockTS
	if wallTS == 0 {
		wallTS = clockOrDefault(p.Clock)().UTC().UnixMilli()
	}

	eventID := p.EventID
	if eventID == "" {
		eventID, err = clock.NewEventID()
		if err != nil {
			return fmt.Errorf("emit %s: new event id: %w", p.OpType, err)
		}
	}

	payload := p.Payload
	if len(payload) == 0 {
		payload = json.RawMessage("null")
	}

	uid, err := emitUIDFor(ctx, tx, p, eventID)
	if err != nil {
		return fmt.Errorf("emit %s: resolve uid: %w", p.OpType, err)
	}

	return insertEmittedEvent(ctx, tx, p.Clock, &model.SyncEvent{
		EventID:           eventID,
		ProjectPrefix:     projectPrefix,
		NodeID:            p.NodeID,
		UID:               uid,
		OpType:            p.OpType,
		Payload:           payload,
		WallClockTS:       wallTS,
		LamportClock:      lamport,
		VectorClock:       vc,
		AuthorID:          authorID,
		AuthorMachineHash: machineHash,
		SyncStatus:        model.SyncStatusPending,
		CreatedAt:         time.Now().UTC(),
	})
}

// insertEmittedEvent persists the validated journal envelope and its local
// projections in the mutation's transaction.
func insertEmittedEvent(ctx context.Context, tx *sql.Tx, now func() time.Time, event *model.SyncEvent) error {
	if validateErr := event.Validate(); validateErr != nil {
		return fmt.Errorf("emit %s: invalid event: %w", event.OpType, validateErr)
	}

	vcJSON, err := json.Marshal(event.VectorClock)
	if err != nil {
		return fmt.Errorf("emit %s: marshal vector_clock: %w", event.OpType, err)
	}

	// Insert the validated local envelope before projecting its journal row.
	_, err = tx.ExecContext(ctx, `
		INSERT INTO sync_events
		  (event_id, project_prefix, node_id, uid, op_type, payload,
		   wall_clock_ts, lamport_clock, vector_clock,
		   author_id, author_machine_hash, sync_status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		event.EventID, event.ProjectPrefix, event.NodeID, nullableString(event.UID),
		string(event.OpType), string(event.Payload),
		event.WallClockTS, event.LamportClock, string(vcJSON),
		event.AuthorID, event.AuthorMachineHash, string(event.SyncStatus),
		event.CreatedAt.Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("emit %s: insert sync_events: %w", event.OpType, err)
	}

	if err := scanDecisions(ctx, tx, clockOrDefault(now), event.EventID); err != nil {
		return fmt.Errorf("index emitted event: %w", err)
	}

	if err := afterEmit(ctx, tx, event); err != nil {
		return fmt.Errorf("emit %s: %w", event.OpType, err)
	}
	return nil
}

// emitClocks bumps and reads the per-event ordering metadata inside the caller's
// tx: the machine hash, the Lamport clock, and the author's vector clock.
func emitClocks(ctx context.Context, tx *sql.Tx, authorID string) (string, int64, model.VectorClock, error) {
	machineHash, err := readOrComputeMachineHash(ctx, tx)
	if err != nil {
		return "", 0, nil, err
	}
	lamport, err := bumpLamport(ctx, tx)
	if err != nil {
		return "", 0, nil, err
	}
	vc, err := bumpAndPersistVectorClock(ctx, tx, authorID)
	if err != nil {
		return "", 0, nil, err
	}
	return machineHash, lamport, vc, nil
}

// maybeRecordHookOrigin records loop-prevention provenance (FR-19.6): if this
// mutation was journaled by an exec hook's command (MTIX_HOOK_ORIGIN set in that
// process's env), the producing hook is stored so the event never re-triggers
// that same hook. A no-op for ordinary mutations.
func maybeRecordHookOrigin(ctx context.Context, tx *sql.Tx, eventID string) error {
	via := os.Getenv("MTIX_HOOK_ORIGIN")
	if via == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO hook_event_origin (event_id, via_hook) VALUES (?, ?)
		 ON CONFLICT(event_id) DO NOTHING`, eventID, via); err != nil {
		return fmt.Errorf("record hook origin: %w", err)
	}
	return nil
}

// emitUIDFor computes the durable node uid to dual-carry on an event
// (ADR-003 §3, §7 Phase 3).
//
// For create_node the uid is the node's STABLE identity: a genuinely new
// node self-anchors uid = its own event_id (ADR-003 §2), but a create_node
// re-emitted for a node that ALREADY has a uid (nodes.uid non-empty — e.g.
// a --force re-backfill) carries that EXISTING uid instead of the fresh
// event_id. Keeping the uid stable across re-create is what lets the hub
// registry treat the re-push as the SAME logical node (a no-op) rather than
// a false collision (ADR-003 §6/§9, MTIX-30.15). Only a node with no uid
// yet self-anchors to the fresh event_id.
//
// For every other op the uid is the target node's uid resolved from
// nodes.uid; if the row has no uid yet (a pre-30.1 row not backfilled) the
// uid stays empty and apply falls back to node_id — the transition never
// forces a value it cannot find.
func emitUIDFor(ctx context.Context, tx *sql.Tx, p emitParams, eventID string) (string, error) {
	if p.OpType == model.OpCreateNode {
		existing, err := resolveEmitUID(ctx, tx, p.NodeID)
		if err != nil {
			return "", err
		}
		if existing != "" {
			return existing, nil
		}
		// Genuinely new node (no uid yet): self-anchor (ADR-003 §2).
		return eventID, nil
	}
	return resolveEmitUID(ctx, tx, p.NodeID)
}

// resolveEmitUID returns the durable uid of the node identified by nodeID
// (its dot-path display id), read from nodes.uid (ADR-003 §3). Used by the
// emitter to dual-carry the uid on every NON-create event. Returns "" (no
// error) when the node row carries no uid yet — apply then falls back to
// node_id, preserving correctness during the transition.
func resolveEmitUID(ctx context.Context, tx *sql.Tx, nodeID string) (string, error) {
	var uid sql.NullString
	err := tx.QueryRowContext(ctx,
		`SELECT uid FROM nodes WHERE id = ?`, nodeID).Scan(&uid)
	if err == sql.ErrNoRows {
		// No local row for this display path (e.g. a dependency target that
		// lives only on another replica). Leave uid empty; apply keys on
		// node_id. Not an error — the caller still emits the event.
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return uid.String, nil
}

// sanitizeAuthorID enforces the FR-18.7 grammar on caller-supplied author
// strings. Returns the input verbatim if valid; falls back to
// authorIDFallback otherwise so a mutation never blocks on a caller
// supplying e.g. "Vimal Menon".
func sanitizeAuthorID(author string) string {
	if authorIDSafePattern.MatchString(author) {
		return author
	}
	// One simple normalization pass before falling back: lowercase +
	// replace spaces and dots with dashes. Common CLI author strings
	// like "Vimal.Menon" or "Vimal Menon" become "vimal-menon", which
	// matches the grammar.
	candidate := strings.ToLower(author)
	candidate = strings.ReplaceAll(candidate, " ", "-")
	candidate = strings.ReplaceAll(candidate, ".", "-")
	if authorIDSafePattern.MatchString(candidate) {
		return candidate
	}
	return authorIDFallback
}

// projectPrefixFromNodeID extracts the prefix from a dot-notation node ID via
// the canonical model.ParseIDProject (split at the LAST dash before the first
// dot), so a multi-hyphen prefix is preserved: "MTIX-DEV-OPS-1.2" ->
// "MTIX-DEV-OPS" (MTIX-39 — cutting at the first dash corrupted the hub
// project_prefix). Returns "" if the ID does not match the expected shape;
// callers fall back to the explicit ProjectCode.
//
// Allowed prefix chars: uppercase A-Z, digits, underscore, dash. Matches
// model.projectPrefixPattern; kept in sync via the unit tests.
func projectPrefixFromNodeID(nodeID string) string {
	prefix := model.ParseIDProject(nodeID)
	for _, r := range prefix {
		isUpper := r >= 'A' && r <= 'Z'
		isDigit := r >= '0' && r <= '9'
		if !isUpper && !isDigit && r != '_' && r != '-' {
			return ""
		}
	}
	return prefix
}

// bumpLamport atomically increments the local Lamport scalar and returns
// the new value. Reads-then-writes happen inside the caller's tx; the
// SQLite write-lock acquired by the surrounding WithTx serializes
// concurrent emitters within the same process.
func bumpLamport(ctx context.Context, tx *sql.Tx) (int64, error) {
	var raw string
	err := tx.QueryRowContext(ctx,
		`SELECT value FROM meta WHERE key = 'meta.sync.lamport'`,
	).Scan(&raw)
	if err != nil {
		return 0, fmt.Errorf("read lamport: %w", err)
	}
	current, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse lamport %q: %w", raw, err)
	}
	next := current + 1
	if _, err := tx.ExecContext(ctx,
		`UPDATE meta SET value = ? WHERE key = 'meta.sync.lamport'`,
		strconv.FormatInt(next, 10),
	); err != nil {
		return 0, fmt.Errorf("write lamport: %w", err)
	}
	return next, nil
}

// bumpAndPersistVectorClock reads the stored VC from meta, bumps the
// entry for authorID, persists the result back, and returns the new
// VC value (a copy — not aliased to internal state).
func bumpAndPersistVectorClock(ctx context.Context, tx *sql.Tx, authorID string) (model.VectorClock, error) {
	var raw string
	err := tx.QueryRowContext(ctx,
		`SELECT value FROM meta WHERE key = 'meta.sync.vector_clock'`,
	).Scan(&raw)
	if err != nil {
		return nil, fmt.Errorf("read vector_clock: %w", err)
	}
	vc := model.VectorClock{}
	if raw != "" && raw != "{}" && raw != "null" {
		if parseErr := json.Unmarshal([]byte(raw), &vc); parseErr != nil {
			return nil, fmt.Errorf("parse vector_clock %q: %w", raw, parseErr)
		}
	}
	vc.Bump(authorID)
	// A local write never fails on the clock's size (MTIX-95.16): bound the
	// clock with the deterministic prune, keeping the bumping author.
	// The authors this replica has emitted under are kept too, so none
	// restarts its counter (see emittingAuthorsKey).
	emitting, stored, err := loadEmittingAuthors(ctx, tx)
	if err != nil {
		return nil, err
	}
	emitting = append([]string{authorID}, emitting...) // the bumping author has top priority
	vc, pruned := vc.Prune(emitting...)
	notePrune(ctx, tx, pruned, authorID)
	if storeErr := storeEmittingAuthors(ctx, tx, emitting, vc, stored); storeErr != nil {
		return nil, storeErr
	}
	if validateErr := vc.Validate(); validateErr != nil {
		return nil, fmt.Errorf("vector_clock invalid after bump: %w", validateErr)
	}
	encoded, err := json.Marshal(vc)
	if err != nil {
		return nil, fmt.Errorf("encode vector_clock: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE meta SET value = ? WHERE key = 'meta.sync.vector_clock'`,
		string(encoded),
	); err != nil {
		return nil, fmt.Errorf("write vector_clock: %w", err)
	}
	// Return a copy so the caller cannot mutate our local view.
	out := make(model.VectorClock, len(vc))
	for k, v := range vc {
		out[k] = v
	}
	return out, nil
}

// enforceQueueLimit reads sync.max_queue_size from meta. If non-zero
// and the count of pending sync_events has reached the cap, returns
// a wrapped model.ErrSyncQueueFull with the documented one-line guide.
//
// The check runs inside the caller's tx so the read-then-insert race
// is closed (the SQLite write lock prevents another tx from inserting
// between the count and the eventual emit).
func enforceQueueLimit(ctx context.Context, tx *sql.Tx) error {
	var capRaw string
	err := tx.QueryRowContext(ctx,
		`SELECT value FROM meta WHERE key = 'sync.max_queue_size'`,
	).Scan(&capRaw)
	if err != nil {
		return fmt.Errorf("read sync.max_queue_size: %w", err)
	}
	cap64, err := strconv.ParseInt(capRaw, 10, 64)
	if err != nil {
		return fmt.Errorf("parse sync.max_queue_size %q: %w", capRaw, err)
	}
	if cap64 <= 0 {
		return nil // 0 == unlimited per FR-18 / SYNC-DESIGN
	}

	var pending int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sync_events WHERE sync_status = 'pending'`,
	).Scan(&pending); err != nil {
		return fmt.Errorf("count pending sync_events: %w", err)
	}

	if pending >= cap64 {
		return fmt.Errorf(
			"%w: %d events pending (cap=%d). "+
				"Run: mtix sync push --force, or set sync.max_queue_size to 0",
			model.ErrSyncQueueFull, pending, cap64,
		)
	}
	return nil
}

// SetDefaultAuthor persists the project-default author identity into
// meta.sync.author_id (MTIX-24). It is the emit fallback used when a mutation
// carries no explicit author and MTIX_AUTHOR_ID is unset. Called at app init
// from the author_id config key; a no-op-equivalent empty value leaves emits
// defaulting to 'cli'. On a read-only store the write is refused; callers treat
// that as non-fatal.
func (s *Store) SetDefaultAuthor(ctx context.Context, author string) error {
	_, err := s.writeDB.ExecContext(ctx,
		`UPDATE meta SET value = ? WHERE key = 'meta.sync.author_id'`, author)
	if err != nil {
		return fmt.Errorf("persist default author: %w", err)
	}
	return nil
}

// resolveEmitAuthor selects the author identity for an emitted event (MTIX-24),
// used as the input to sanitizeAuthorID. Precedence:
//  1. an explicit non-empty author from the mutation (e.g. claim's agentID) —
//     the actor is known, so honor it;
//  2. the MTIX_AUTHOR_ID env — the per-process override an agent sets in its
//     bootstrap (the realistic same-machine-agents deployment);
//  3. meta.sync.author_id — the persisted project default (from config
//     author_id), if the app wrote one;
//  4. authorIDFallback ('cli').
//
// This replaces the old blanket 'cli' default that made every CLI process share
// one author (VC-Equal, so the hub never logged their concurrent edits).
func resolveEmitAuthor(ctx context.Context, tx *sql.Tx, explicit string) string {
	if explicit != "" {
		return explicit
	}
	if v := os.Getenv(AuthorIDEnv); v != "" {
		return v
	}
	var stored string
	if err := tx.QueryRowContext(ctx,
		`SELECT value FROM meta WHERE key = 'meta.sync.author_id'`,
	).Scan(&stored); err == nil && stored != "" {
		return stored
	}
	return authorIDFallback
}

// readOrComputeMachineHash returns the cached machine_hash from meta;
// computes via clock.MachineHash and persists if the cached value is
// empty (first-emit-on-this-machine). Subsequent emits read straight
// from meta — no re-compute.
func readOrComputeMachineHash(ctx context.Context, tx *sql.Tx) (string, error) {
	var hash string
	err := tx.QueryRowContext(ctx,
		`SELECT value FROM meta WHERE key = 'meta.sync.machine_hash'`,
	).Scan(&hash)
	if err != nil {
		return "", fmt.Errorf("read machine_hash: %w", err)
	}
	if hash != "" {
		return hash, nil
	}
	computed, err := clock.MachineHash()
	if err != nil {
		return "", fmt.Errorf("compute machine_hash: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE meta SET value = ? WHERE key = 'meta.sync.machine_hash'`,
		computed,
	); err != nil {
		return "", fmt.Errorf("persist machine_hash: %w", err)
	}
	return computed, nil
}
