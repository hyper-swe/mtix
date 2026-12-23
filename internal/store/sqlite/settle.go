// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/hyper-swe/mtix/internal/model"
)

// Local claim + eager settlement engine (ADR-003 §4 / MTIX-30.3).
//
// A node has two identifiers (ADR-003 §2): the display_path (the dot-path id,
// the only thing surfaced) and the durable uid (its create_node event id). A
// node whose trailing number is not yet hub-confirmed is PROVISIONAL — its
// display_path carries a uid segment (model.IsProvisional) and is collision-free
// by construction (ADR-003 §4). A node is SETTLED once it and all ancestors hold
// a hub-confirmed clean (fully-numeric) number.
//
// This file implements the CLIENT side of the claim protocol (ADR-003 §4):
//
//   - ClaimNextSeq      — eager LOCAL claim of the next free sibling number,
//     backed by the same atomic sequence used for normal id generation
//     (FR-2.7). It never touches the network, so the create call never blocks.
//   - SettleNode        — the hub-facing settlement of ONE provisional node:
//     claim a clean candidate, ask the Settler to confirm the claim against the
//     hub registry, and (on confirm) renumber the node to that clean number. On
//     a renumber-required outcome it claims the NEXT free number and retries; on
//     an unreachable hub it leaves the node provisional for the next sync.
//   - PendingSettlements — the worklist a background settler drains on each sync:
//     provisional nodes whose ancestors are all already settled, shallow-first,
//     so a parent settles before its children (a clean child cannot live under an
//     unsettled ancestor, ADR-003 §5).
//
// INVARIANT (ADR-003 §4): a node's claim-confirm happens-before that node is
// first treated as settled. SettleNode enforces this by calling the Settler for
// the CLEAN candidate path and only committing the clean renumber after the
// Settler confirms; an unreachable hub or a transport error leaves the node
// provisional and unchanged. A renumber is therefore never observable as settled
// without a prior confirm.
//
// Threat model (ADR-003 §9, §14): the Settler/registry is a LIVENESS mechanism,
// not a security boundary. A broken or hostile hub can at worst force a retry to
// the next number; it can never lose or corrupt a node, because the canonical
// node always lives in this local store and a failed settlement is a no-op.

// SettleOutcome is the result of asking the hub registry to confirm one claim of
// a clean (project, parent, number) under the claim protocol (ADR-003 §4, §6).
type SettleOutcome int

const (
	// SettleConfirmed means the registry accepted the claim: the candidate
	// number is the node's and it may be committed as settled (ADR-003 §4).
	SettleConfirmed SettleOutcome = iota
	// SettleRenumberRequired means the candidate number is already held by a
	// DIFFERENT node on the hub (first-writer-wins, ADR-003 §6); the claimer
	// must retry the next free number.
	SettleRenumberRequired
	// SettleUnreachable means the hub could not be reached, so the claim is
	// neither confirmed nor rejected; the node stays provisional and re-attempts
	// on the next sync (ADR-003 §4 offline fallback).
	SettleUnreachable
)

// ClaimRequest describes one claim a Settler is asked to confirm against the hub
// registry (ADR-003 §4, §6). It carries the node's durable uid (its stable
// logical identity, ADR-003 §2) and the clean candidate it wants to settle into.
type ClaimRequest struct {
	// UID is the node's durable identity (its create_node event id, ADR-003 §2).
	UID string
	// ProjectPrefix is the FR-2.1a project prefix of the contested namespace.
	ProjectPrefix string
	// ParentID is the settled display_path of the node's parent ("" for a root).
	ParentID string
	// DisplayPath is the clean, fully-numeric candidate id being claimed.
	DisplayPath string
	// Seq is the trailing sibling number of DisplayPath.
	Seq int
}

// Settler confirms a clean-number claim against the hub registry (ADR-003 §4).
// Implementations live in the sync transport; this store-side interface keeps
// the settlement engine decoupled from the transport (and from postgres), so the
// claim/retry/provisional-fallback logic is unit-testable with a double.
//
// ConfirmClaim MUST be safe for concurrent use and MUST classify a transport /
// connectivity failure as SettleUnreachable (with a nil error) rather than
// returning an error, so the engine can apply the offline fallback. A non-nil
// error is reserved for unexpected faults and aborts the settlement, leaving the
// node unchanged (ADR-003 §9).
type Settler interface {
	ConfirmClaim(ctx context.Context, req ClaimRequest) (SettleOutcome, error)
}

// ErrHubUnreachable is returned by SettleNode when the Settler reports the hub
// unreachable, so the node stays provisional and is retried on the next sync
// (ADR-003 §4 offline fallback). It is an expected, non-fatal condition.
var ErrHubUnreachable = errors.New("hub unreachable: node remains provisional")

// ErrAncestorUnsettled is returned by SettleNode when a node cannot settle
// because an ancestor is still provisional. A clean child cannot exist under an
// unsettled ancestor (ADR-003 §5), so the ancestor must settle first.
var ErrAncestorUnsettled = errors.New("ancestor not yet settled")

// ErrRelayCarried is returned by SettleNode when the store has relay history,
// so a provisional node may have been published to or ingested from the file
// relay. A relay-carried task is never settled or renumbered (ADR-003
// Addendum C, FR-21 §7): relay peers already hold it at its provisional path.
var ErrRelayCarried = errors.New("relay-carried node is never settled")

// relayTouched reports whether this store has ever published to or ingested
// from the file relay: the push cursor moved past zero, or any per-peer ingest
// cursor exists. It is the fail-closed test for "may be relay-carried"; both
// tables are local-only and never synced (FR-21 §5.7, §6.3). Reads only.
func (s *Store) relayTouched(ctx context.Context) (bool, error) {
	// Counts relay publish progress (push cursor above zero) and ingest
	// positions; either means a provisional node may already be on the relay.
	var n int
	err := s.readDB.QueryRowContext(ctx, `
		SELECT COALESCE((SELECT cursor FROM relay_push_cursor WHERE id = 1), 0) > 0
		    OR (SELECT COUNT(*) FROM relay_ingest_cursor) > 0`).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("read relay history: %w", err)
	}
	return n > 0, nil
}

// ClaimNextSeq atomically claims and returns the next free sibling sequence
// number under parentID within project (ADR-003 §4 eager local claim). It is the
// same atomic, collision-free counter used for normal id generation (FR-2.7), so
// a burst of concurrent sibling claims each receive a distinct number. parentID
// is the parent's display_path ("" for a project root). This is a purely LOCAL
// operation — it never contacts the hub, which is why a create that calls it
// never blocks on the network (ADR-003 §4).
func (s *Store) ClaimNextSeq(ctx context.Context, project, parentID string) (int, error) {
	return s.NextSequence(ctx, sequenceKey(project, parentID))
}

// sequenceKey builds the per-namespace sequence key '{project}:{parent_dotpath}'
// used by NextSequence (FR-2.7); the root namespace has an empty parent.
func sequenceKey(project, parentID string) string {
	return project + ":" + parentID
}

// RenumberForHubRejection resolves a hub renumber-required outcome locally
// (ADR-003 §6, MTIX-30.7, MTIX-95.37). The hub rejected this node's
// create_node because the number is already held by a different node
// (first-writer-wins); the outcome's event id IS the node's durable uid
// (uid == create-event id, ADR-003 §2). It re-claims the next free sibling
// number under the node's parent and renumbers the node's whole subtree to
// it (renumberSubtreeTx, ADR-003 §5), then, in the SAME transaction,
// requeues the create and re-addresses every pending event of the subtree
// to the new numbers (requeueRenumberedEvents), so no event of the task
// travels under the old number, which now belongs to the teammate's task.
// A task deleted locally is renumbered too: its creation is rejected like
// any other and its delete event follows it. Returns the node's new
// display_path.
//
// A claimed number can be taken in the LOCAL store (the colliding id minted
// at create time, or a sibling claimed earlier), so it claims strictly
// increasing numbers until the local namespace is free — the local mirror
// of the registry's retry-on-taken (ADR-003 §6, §12 sc.9), bounded so a
// corrupt counter can never spin forever.
func (s *Store) RenumberForHubRejection(ctx context.Context, uid string) (string, error) {
	return s.renumberForHub(ctx, uid, false)
}

// renumberForHub is the body of RenumberForHubRejection; unlessPublished makes
// each attempt's transaction refuse a creation the relay carries.
func (s *Store) renumberForHub(ctx context.Context, uid string, unlessPublished bool) (string, error) {
	target, err := s.loadRenumberTarget(ctx, uid)
	if err != nil {
		return "", err
	}

	const maxAttempts = 10000
	for attempt := 0; attempt < maxAttempts; attempt++ {
		seq, claimErr := s.ClaimNextSeq(ctx, target.project, target.parentID)
		if claimErr != nil {
			return "", fmt.Errorf("claim next seq for %s: %w", target.id, claimErr)
		}
		newID := model.BuildID(target.project, target.parentID, seq)
		renErr := s.WithTx(ctx, func(tx *sql.Tx) error {
			if unlessPublished {
				if pub, err := relayPublished(ctx, tx, uid); err != nil {
					return err
				} else if pub {
					return ErrRelayPublishedCreate
				}
			}
			return s.renumberAndRequeue(ctx, tx, target, seq, newID)
		})
		switch {
		case errors.Is(renErr, ErrRelayPublishedCreate):
			return "", renErr
		case renErr == nil:
			return newID, nil
		case errors.Is(renErr, model.ErrAlreadyExists):
			continue // number taken locally; claim the next one
		default:
			return "", fmt.Errorf("renumber %s -> seq %d: %w", target.id, seq, renErr)
		}
	}
	return "", fmt.Errorf("renumber %s for hub rejection: no free sibling after %d attempts",
		target.id, maxAttempts)
}

// renumberAndRequeue moves target's subtree to sibling number seq (newID)
// and requeues its events in one transaction (MTIX-95.37): the numbers and
// the events that name them change together or not at all.
func (s *Store) renumberAndRequeue(ctx context.Context, tx *sql.Tx, target settleTarget, seq int, newID string) error {
	node, err := lockAnyNodeForRenumber(ctx, tx, target.id)
	if err != nil {
		return err
	}
	if err := s.renumberRecorded(ctx, tx, target.id, node, seq, model.HistoryOriginSystem); err != nil {
		return err
	}
	if err := requeueRenumberedEvents(ctx, tx, target.uid, target.id, newID); err != nil {
		return fmt.Errorf("re-queue renumbered create %s: %w", target.uid, err)
	}
	return s.finishDecisionRewrite(ctx, tx)
}

// settleTarget holds the columns SettleNode needs about the node being settled.
type settleTarget struct {
	uid      string
	id       string
	project  string
	parentID string
}

// SettleNode drives the hub-facing settlement of one provisional node, keyed by
// its durable uid (ADR-003 §4 claim protocol). It returns the node's settled
// (clean, numeric) display_path on success.
//
// Flow (ADR-003 §4):
//  1. Resolve the node by uid. An already-settled (clean) node is an idempotent
//     no-op — it confirms nothing and is returned as-is.
//  2. Refuse if any ancestor is still provisional (ErrAncestorUnsettled): a
//     clean child cannot exist under an unsettled ancestor (ADR-003 §5).
//  3. Claim the next free sibling number locally (ClaimNextSeq) and ask the
//     Settler to confirm that CLEAN candidate against the hub registry.
//  4. On SettleConfirmed: renumber the node (and its subtree) to the clean
//     number in a single transaction (RenumberSubtree, ADR-003 §5) and return.
//  5. On SettleRenumberRequired: the number is taken on the hub — claim the next
//     free number and retry (bounded), per first-writer-wins (ADR-003 §6).
//  6. On SettleUnreachable: leave the node provisional and return
//     ErrHubUnreachable for retry on the next sync (ADR-003 §4 offline fallback).
//
// INVARIANT (ADR-003 §4): the claim-confirm (step 3) happens-before the node is
// observable as settled (step 4). The clean renumber is committed only after the
// Settler confirms, so the node is never surfaced as settled without a confirm.
func (s *Store) SettleNode(ctx context.Context, settler Settler, uid string) (string, error) {
	target, err := s.loadSettleTarget(ctx, uid)
	if err != nil {
		return "", err
	}

	// Idempotent: an already-clean node is settled; nothing to confirm.
	if !model.IsProvisional(target.id) {
		return target.id, nil
	}

	// A relay-carried provisional is never settled (ADR-003 Addendum C).
	touched, err := s.relayTouched(ctx)
	if err != nil {
		return "", err
	}
	if touched {
		return "", fmt.Errorf("settle %s: %w", target.id, ErrRelayCarried)
	}

	// A clean child requires a settled parent (ADR-003 §5).
	if model.IsProvisional(target.parentID) {
		return "", fmt.Errorf("settle %s under %s: %w",
			target.id, target.parentID, ErrAncestorUnsettled)
	}

	return s.settleWithRetry(ctx, settler, target)
}

// maxSettleAttempts bounds the retry-on-taken loop (ADR-003 §4, §6). Each
// attempt claims a fresh, strictly higher number, so contention resolves quickly;
// the bound guards against a pathological or misbehaving hub (ADR-003 §9).
const maxSettleAttempts = 64

// settleWithRetry runs the claim → confirm → renumber loop with retry-on-taken
// (ADR-003 §4, §6). Each iteration claims a NEW number, so a taken number is
// never re-tried and siblings converge to distinct numbers.
func (s *Store) settleWithRetry(
	ctx context.Context, settler Settler, target settleTarget,
) (string, error) {
	for attempt := 0; attempt < maxSettleAttempts; attempt++ {
		seq, err := s.ClaimNextSeq(ctx, target.project, target.parentID)
		if err != nil {
			return "", fmt.Errorf("settle %s: claim seq: %w", target.id, err)
		}
		candidate := model.BuildID(target.project, target.parentID, seq)

		outcome, err := settler.ConfirmClaim(ctx, ClaimRequest{
			UID:           target.uid,
			ProjectPrefix: target.project,
			ParentID:      target.parentID,
			DisplayPath:   candidate,
			Seq:           seq,
		})
		if err != nil {
			return "", fmt.Errorf("settle %s: confirm claim %s: %w", target.id, candidate, err)
		}

		switch outcome {
		case SettleConfirmed:
			// Claim confirmed (happens-before): commit the clean renumber.
			if rErr := s.RenumberSubtree(ctx, target.id, seq); rErr != nil {
				return "", fmt.Errorf("settle %s -> %s: renumber: %w", target.id, candidate, rErr)
			}
			return candidate, nil
		case SettleRenumberRequired:
			// Number taken on the hub (first-writer-wins): retry the next free.
			continue
		case SettleUnreachable:
			return "", fmt.Errorf("settle %s: %w", target.id, ErrHubUnreachable)
		default:
			return "", fmt.Errorf("settle %s: unknown settle outcome %d", target.id, outcome)
		}
	}
	return "", fmt.Errorf("settle %s: gave up after %d taken-number retries: %w",
		target.id, maxSettleAttempts, ErrAlreadyClaimedNumber)
}

// ErrAlreadyClaimedNumber is returned when the retry-on-taken loop exhausts its
// attempt budget — every candidate it claimed was already taken on the hub. This
// is degenerate (a misbehaving or saturated hub, ADR-003 §9) and leaves the node
// provisional and intact for a later retry.
var ErrAlreadyClaimedNumber = errors.New("exhausted claim retries: every candidate number was taken")

// loadSettleTarget resolves a node by its durable uid for settlement, returning
// its current id, project, and parent display_path (ADR-003 §4). Returns
// model.ErrNotFound when no live node carries the uid.
func (s *Store) loadSettleTarget(ctx context.Context, uid string) (settleTarget, error) {
	if uid == "" {
		return settleTarget{}, fmt.Errorf("settle: empty uid: %w", model.ErrNotFound)
	}
	t := settleTarget{uid: uid}
	var parent sql.NullString
	// The live node holding uid; "uid <> ''" lets the partial idx_nodes_uid
	// serve it instead of a read of every node (MTIX-95.47).
	err := s.readDB.QueryRowContext(ctx,
		`SELECT id, project, parent_id FROM nodes WHERE uid = ? AND uid <> '' AND deleted_at IS NULL`,
		uid).Scan(&t.id, &t.project, &parent)
	if errors.Is(err, sql.ErrNoRows) {
		return settleTarget{}, fmt.Errorf("settle uid %s: %w", uid, model.ErrNotFound)
	}
	if err != nil {
		return settleTarget{}, fmt.Errorf("settle: load node for uid %s: %w", uid, err)
	}
	t.parentID = parent.String
	return t, nil
}

// loadRenumberTarget is loadSettleTarget for the hub-rejection renumber: the
// node holding uid may be soft-deleted, because a task deleted locally is
// still rejected by the hub as a renumber when its creation is sent
// (MTIX-95.37). A live node wins over a deleted one with the same uid.
func (s *Store) loadRenumberTarget(ctx context.Context, uid string) (settleTarget, error) {
	if uid == "" {
		return settleTarget{}, fmt.Errorf("renumber: empty uid: %w", model.ErrNotFound)
	}
	t := settleTarget{uid: uid}
	var parent sql.NullString
	// The node holding uid, live first; "uid <> ''" lets the partial
	// idx_nodes_uid serve it (MTIX-95.47).
	err := s.readDB.QueryRowContext(ctx,
		`SELECT id, project, parent_id FROM nodes WHERE uid = ? AND uid <> ''
		 ORDER BY deleted_at IS NULL DESC LIMIT 1`,
		uid).Scan(&t.id, &t.project, &parent)
	if errors.Is(err, sql.ErrNoRows) {
		return settleTarget{}, fmt.Errorf("renumber uid %s: %w", uid, model.ErrNotFound)
	}
	if err != nil {
		return settleTarget{}, fmt.Errorf("renumber: load node for uid %s: %w", uid, err)
	}
	t.parentID = parent.String
	return t, nil
}

// PendingSettlements returns, shallow-first, the uids of live provisional nodes
// that are READY to settle — i.e. whose ancestors are all already settled (their
// parent_id is clean), so settling each one is legal (a clean child cannot live
// under an unsettled ancestor, ADR-003 §5). A node still under an unsettled
// ancestor is intentionally omitted; it becomes ready once that ancestor
// settles. This is the worklist the background settler drains on each sync
// (ADR-003 §4 next-sync retry). The shallow-first order means a provisional
// parent settles before its provisional children, which then become ready.
func (s *Store) PendingSettlements(ctx context.Context) ([]string, error) {
	// A store with relay history settles nothing: its provisional nodes may be
	// relay-carried, and a relay-carried task is never settled (ADR-003 Addendum C).
	touched, err := s.relayTouched(ctx)
	if err != nil {
		return nil, err
	}
	if touched {
		return nil, nil
	}
	rows, err := s.readDB.QueryContext(ctx,
		`SELECT uid, id, parent_id FROM nodes
		 WHERE deleted_at IS NULL AND uid IS NOT NULL AND uid <> ''
		 ORDER BY depth ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("scan pending settlements: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var pending []string
	for rows.Next() {
		var uid, id string
		var parent sql.NullString
		if scanErr := rows.Scan(&uid, &id, &parent); scanErr != nil {
			return nil, fmt.Errorf("scan pending settlement row: %w", scanErr)
		}
		if !model.IsProvisional(id) {
			continue // already settled
		}
		if model.IsProvisional(parent.String) {
			continue // ancestor not settled yet; not ready this pass
		}
		pending = append(pending, uid)
	}
	return pending, rows.Err()
}
