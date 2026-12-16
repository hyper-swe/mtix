// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"fmt"
)

// clearDiscardedJournal removes the board and every cursor keyed to its journal.
func clearDiscardedJournal(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{
		`DELETE FROM sync_conflicts`,
		`DELETE FROM applied_events`,
		`DELETE FROM sync_sweep_pending`,
		`DELETE FROM sync_quarantine`, // pulled rows: pulled again (MTIX-95.11); push holds: their events go below (MTIX-95.12)
		// Remove provenance only for identities actually discarded by this wipe.
		`DELETE FROM decision_local_writes WHERE event_id IN (SELECT event_id FROM sync_events)`,
		`DELETE FROM sync_events`,
		// The inbox bookkeeping is keyed to sync_events.rowid, and
		// sync_events has no AUTOINCREMENT: once the journal is
		// wiped the next insert takes rowid 1 again, so any
		// surviving watermark or ack row sits ABOVE the entire new
		// journal and InboxList hides real, post-discard messages
		// until the journal grows back past the old tail (MTIX-66).
		// Cleared in the SAME tx as the wipe — a rollback that left
		// these dropped would strand the inbox the other way.
		`DELETE FROM agent_inbox_cursor`,
		`DELETE FROM agent_inbox_ack`,
		`DELETE FROM agent_inbox_cursor_marks`, // keyed to the same reusable rowids (MTIX-112.3)
		`DELETE FROM inbox_deliveries`,
		// Same reset, the dispatcher's side of it (MTIX-76). The
		// scan floor is worse than the inbox watermark: every floor
		// advance is monotonic (MAX), so a floor left above the new
		// tail can never come back down and NO hook fires again
		// until the journal grows past it. Clearing the row restores
		// the default floor of 0, which is the honest position for
		// an empty journal — and a pull straight after the discard
		// still sees preTail == 0 and re-seeds the floor at the tail
		// through the existing bootstrap path, so pulled history
		// does not arrive as a backlog storm.
		`DELETE FROM hook_dispatch_cursor`,
		`DELETE FROM hook_dispatch_ledger`,
		// The relay publish position, same reset (MTIX-77). FR-21
		// §5.7 grounds the soundness of ordered-membership
		// tail-verify on this cursor and the journal living in one
		// store, so that a restore "rewinds cursor and journal
		// together, atomically"; the clause anticipated the cursor
		// leaving the store, not the journal moving without it.
		// Rewinding here in the same tx is what keeps that
		// invariant true. A publisher that already ran its
		// once-per-run tail-verify would otherwise resume from the
		// stale position and never frame the events beneath it —
		// the silent hole §6.2's advance-after-append ordering
		// exists to prevent.
		//
		// UPDATE, never DELETE: this row also carries pub_epoch and
		// next_rs, the publisher's identity in every frame. A
		// missing row reports as epoch 1 / next_rs 1, which would
		// rewind that identity and let a peer past epoch 1 collide
		// with its own published history. Preserving both is the
		// §6.8 republish shape — the same events re-emitted under
		// FRESH relay sequences, deduped downstream.
		`UPDATE relay_push_cursor SET cursor = 0 WHERE id = 1`,
		// The journal's rowids restart, so the published mark (rowids)
		// restarts with them; it rises again as the publisher reads.
		`DELETE FROM meta WHERE key = 'meta.relay.published_hwm'`,
		// Witness that the journal's rowid space restarted
		// (MTIX-79, FR-21 §5.7 v1.3.6). Cursors above can be
		// rewound because this function knows about them; a
		// verification ATTESTATION held in another process's memory
		// cannot be, so the publisher is given something to notice
		// with instead. Monotonic and never reset: a
		// discard/restore/discard cycle must never return to an
		// earlier generation, or an attestation taken during the
		// first would validate against the third. Self-seeding, so
		// a store predating this key needs no migration step.
		`INSERT INTO meta (key, value) VALUES ('meta.sync.journal_generation', '1')
			 ON CONFLICT(key) DO UPDATE SET value = CAST(CAST(value AS INTEGER) + 1 AS TEXT)`,
		`DELETE FROM dependencies`,
		`DELETE FROM nodes`,
		`UPDATE meta SET value = '0' WHERE key = 'meta.sync.lamport'`,
		resetPullCursorSQL, // both halves of the pull cursor (MTIX-95.4)
		// Never swept again: the next pull diffs the full hub history from
		// the first id, with no saved full-diff progress (MTIX-95.5).
		`UPDATE meta SET value = '' WHERE key = 'meta.sync.last_sweep_at'`,
		`UPDATE meta SET value = '' WHERE key = 'meta.sync.sweep_after_id'`,
		`UPDATE meta SET value = '' WHERE key = 'meta.sync.sweep_after_created_at'`,
		`UPDATE meta SET value = '' WHERE key = 'meta.sync.sweep_started_at'`,
		`UPDATE meta SET value = '{}' WHERE key = 'meta.sync.vector_clock'`,
		`UPDATE meta SET value = '' WHERE key = 'meta.sync.first_event_hash'`,
		`UPDATE meta SET value = '' WHERE key = 'meta.sync.project_prefix'`,
		`UPDATE meta SET value = '' WHERE key = 'meta.sync.machine_hash'`,
		`DELETE FROM sync_projects`,
	} {
		if _, txErr := tx.ExecContext(ctx, stmt); txErr != nil {
			return fmt.Errorf("DiscardLocal: %s: %w", stmt, txErr)
		}
	}
	return nil
}
