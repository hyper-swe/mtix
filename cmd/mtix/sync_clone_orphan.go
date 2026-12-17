// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/postgres/transport"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// Orphaned dependent events in a clone (MTIX-95.37.1). A hub that already
// holds events pushed under an old number by a client before 0.5.4 (the claim
// or child create of a creation the hub renumbered, MTIX-95.37) has events
// whose task this clone never creates. Applying one returns ErrNotFound. Pull
// quarantines such an event; the clone does the same, in the batch's
// transaction and the event's own savepoint, so the clone completes, the
// event is kept raw in sync_quarantine (source pull, reason starting with
// sqlite.CloneOrphanReason) and is retried by every pull. Every other apply
// failure still fails the clone.

// cloneHold says why applyCloneEvent quarantined an event.
type cloneHold int

const (
	// holdNone: the event applied, or was already quarantined (not reported again).
	holdNone cloneHold = iota
	// holdMissing: its task, or the parent of a creation, does not exist in this clone.
	holdMissing
	// holdMissingTarget: a link_dep whose own task exists here and whose target does not.
	holdMissingTarget
	// holdMissingBoth: a link_dep with neither its task nor its target here.
	holdMissingBoth
	// holdBehind: its task exists or may exist, but a creation it depends on is
	// quarantined; it waits behind it and applies after it.
	holdBehind
)

// cloneHeld is an event a committed batch newly quarantined, for the report.
type cloneHeld struct {
	event *model.SyncEvent
	kind  cloneHold
}

// applyCloneEvent applies e in its own savepoint and returns why this call
// stored e in the quarantine, or holdNone: holdMissing when its apply failed
// with ErrNotFound or it is a creation whose parent task is absent (for a
// link, missingKind names the absent end),
// holdBehind when it waits behind a quarantined creation. An event already
// quarantined (an interrupted clone resumed) is left as it is and is not
// reported again. Any other apply failure is returned.
func applyCloneEvent(ctx context.Context, tx *sql.Tx, in pullIngest, e *model.SyncEvent) (hold cloneHold, err error) {
	already, err := sqlite.IsQuarantined(ctx, tx, e.EventID)
	if err != nil {
		return holdNone, fmt.Errorf("check quarantine %s: %w", format.EventID(e.EventID), err)
	}
	if already {
		return holdNone, nil
	}
	// An event about a task whose creation is quarantined waits behind it,
	// as in a pull: applied first it could be a no-op (a delete) that the
	// retry of the creation would later undo (MTIX-95.37).
	behind, err := refuseBehindQuarantinedCreate(ctx, tx, e)
	if err != nil {
		return holdNone, err
	}
	if behind != nil {
		return holdBehind, quarantineCloneOrphan(ctx, tx, in, e, sqlite.CloneHeldBehindReason, behind)
	}
	rejected, err := applyPulledEvent(ctx, tx, e, in.apply)
	if err != nil {
		return holdNone, err
	}
	if rejected == nil {
		return holdNone, nil
	}
	orphan, err := isOrphanFailure(ctx, tx, e, rejected)
	if err != nil {
		return holdNone, err
	}
	if !orphan {
		return holdNone, fmt.Errorf("apply %s: %w", format.EventID(e.EventID), rejected)
	}
	kind, err := missingKind(ctx, tx, e)
	if err != nil {
		return holdNone, err
	}
	return kind, quarantineCloneOrphan(ctx, tx, in, e, sqlite.CloneNotFoundReason, rejected)
}

// quarantineCloneOrphan stores e in the quarantine as source pull with a
// reason that starts with sqlite.CloneOrphanReason, the clone-origin marker,
// then detail (why it is held) and the cause.
func quarantineCloneOrphan(ctx context.Context, tx *sql.Tx, in pullIngest, e *model.SyncEvent, detail string, cause error) error {
	reason := fmt.Errorf("%s%s: %w", sqlite.CloneOrphanReason, detail, cause)
	return quarantinePulledEvent(ctx, tx, in, quarantineSourcePull, e, reason)
}

// isOrphanFailure reports whether rejected, the failed apply of e, means the
// event depends on a task this clone never creates: the apply could not find
// its node (ErrNotFound), or e creates a task whose parent is absent (the
// insert then fails its foreign key, a child create pushed under an old
// number). Called after the savepoint undid the apply's writes.
func isOrphanFailure(ctx context.Context, tx *sql.Tx, e *model.SyncEvent, rejected error) (bool, error) {
	if errors.Is(rejected, model.ErrNotFound) {
		return true, nil
	}
	if e.OpType == model.OpLinkDep {
		return linkDepEndMissing(ctx, tx, e)
	}
	if e.OpType != model.OpCreateNode {
		return false, nil
	}
	var p model.CreateNodePayload
	if err := json.Unmarshal(e.Payload, &p); err != nil || p.ParentID == "" {
		return false, nil
	}
	var n int
	// Whether the parent task the creation names exists here.
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM nodes WHERE id = ?`, p.ParentID).Scan(&n); err != nil {
		return false, fmt.Errorf("check parent of %s: %w", format.EventID(e.EventID), err)
	}
	return n == 0, nil
}

// linkDepEndMissing reports whether a link_dep e joins a task this clone
// does not hold, so its insert failed the dependencies foreign key
// (MTIX-112.17.16.38). Pull quarantines such an edge; the clone does the
// same, and the edge applies when the task's creation arrives. Each end is
// checked, as 0 or 1, against the id the apply inserts: the source is the
// live task holding the event's uid, else the event's own node id
// (fromIDForDepEdge); the target is the payload's node id. Either absent
// means orphan. An edge whose payload cannot be read, or whose ends both
// exist, is not an orphan.
func linkDepEndMissing(ctx context.Context, tx *sql.Tx, e *model.SyncEvent) (bool, error) {
	target := linkTarget(e)
	if target == "" {
		return false, nil
	}
	from, to, err := linkEndsHere(ctx, tx, e, target)
	return err == nil && (!from || !to), err
}

// linkTarget returns the task a link_dep points to, or "" when e is no
// link_dep or its payload cannot be read.
func linkTarget(e *model.SyncEvent) string {
	var p model.LinkDepPayload
	if e.OpType != model.OpLinkDep || json.Unmarshal(e.Payload, &p) != nil {
		return ""
	}
	return p.DependsOnNodeID
}

// linkEndsHere reports whether this clone holds the source and the target of
// the link_dep e, as linkDepEndMissing describes.
func linkEndsHere(ctx context.Context, tx *sql.Tx, e *model.SyncEvent, target string) (from, to bool, err error) {
	// Whether the resolved source id and the target id exist as nodes. A
	// soft-deleted row still satisfies the dependencies foreign key. The
	// source is the live uid holder when the event carries a uid (the
	// partial idx_nodes_uid serves "uid <> ''"), else the event node id.
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM nodes WHERE id = COALESCE(
		            (SELECT id FROM nodes WHERE uid = ? AND uid <> '' AND deleted_at IS NULL), ?)),
		        EXISTS(SELECT 1 FROM nodes WHERE id = ?)`,
		e.UID, e.NodeID, target).Scan(&from, &to); err != nil {
		return false, false, fmt.Errorf("check ends of %s: %w", format.EventID(e.EventID), err)
	}
	return from, to, nil
}

// missingKind says which task the orphan e lacks here: for a link its source,
// its target or both, so the report never calls the link's own task missing
// when only the target is (MTIX-112.17.16.30); otherwise the event's own task.
func missingKind(ctx context.Context, tx *sql.Tx, e *model.SyncEvent) (cloneHold, error) {
	target := linkTarget(e)
	if target == "" {
		return holdMissing, nil
	}
	from, to, err := linkEndsHere(ctx, tx, e, target)
	switch {
	case err != nil:
		return holdNone, err
	case from && !to:
		return holdMissingTarget, nil
	case !from && !to:
		return holdMissingBoth, nil
	}
	return holdMissing, nil
}

// reportCloneOrphans names, on w, each event a committed batch quarantined,
// and says which task does not exist here, its own or the target of a link,
// or that it waits behind a quarantined creation.
func reportCloneOrphans(w io.Writer, held []cloneHeld) {
	for _, h := range held {
		why := "its task does not exist in this clone"
		switch h.kind {
		case holdMissingTarget:
			why = "its target " + format.EventID(linkTarget(h.event)) + " does not exist in this clone"
		case holdMissingBoth:
			why = "its task and its target " + format.EventID(linkTarget(h.event)) + " do not exist in this clone"
		case holdBehind:
			why = "held behind a quarantined creation; it applies after the creation"
		}
		fmt.Fprintf(w, "clone: quarantined event %s (%s on %s): %s; see 'mtix sync quarantine list'\n",
			format.EventID(h.event.EventID), h.event.OpType, format.EventID(h.event.NodeID), why)
	}
}

// cloneCompleteLine is the line `mtix sync clone` prints on success: the
// events applied, the batches, and, when any, the orphaned events held in
// the quarantine with the next step.
func cloneCompleteLine(pulled, batches, orphans int) string {
	line := fmt.Sprintf("clone complete: %d events applied across %d batches", pulled, batches)
	if orphans > 0 {
		line += fmt.Sprintf("; %d orphaned events quarantined (a task each needs does not exist here); "+
			"run 'mtix sync quarantine list' to see them and 'mtix sync doctor' for the fix", orphans)
	}
	return line + "\n"
}

// countCloneOrphans returns how many orphaned events the clone quarantined.
func countCloneOrphans(ctx context.Context, st *sqlite.Store) (int, error) {
	n, err := st.CountQuarantinedCloneOrphans(ctx)
	if err != nil {
		return 0, err
	}
	return n, nil
}

// finishClone prints the clone's completion line with the number of orphaned
// events it quarantined (MTIX-95.37.1).
func finishClone(ctx context.Context, stdout, stderr io.Writer, pulled, batches int) error {
	orphans, err := countCloneOrphans(ctx, app.store)
	if err != nil {
		return wrapSyncErr(stderr, "count orphans", err)
	}
	fmt.Fprint(stdout, cloneCompleteLine(pulled, batches, orphans))
	return nil
}

// resetCloneState resets the pull state a clone rebuilds. A fresh clone (the
// start of the log) clears the whole quarantine. A resumed one, which starts
// after its saved checkpoint, keeps the clone-origin orphans the committed
// batches quarantined, since it never re-reads those events, and clears the
// rest (MTIX-95.37.1).
func resetCloneState(ctx context.Context, st *sqlite.Store, since transport.PullCursor) error {
	if since == (transport.PullCursor{}) {
		return resetPullState(ctx, st)
	}
	if err := resetLateEventSweep(ctx, st); err != nil {
		return err
	}
	return st.ClearQuarantineExceptCloneOrphans(ctx)
}
