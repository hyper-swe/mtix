// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

// relayOwedDDL is additive local metadata, never exported or synced
// (MTIX-112.17.16.37.2). The relay publisher frames a journal row only when
// the creation of every task on its lines is framed before it; a row that is
// not publishable yet is recorded here, before the batch is appended, and
// leaves the table when it is released. seq is the row's journal rowid (0 when
// unknown); subject_uid and subject_node name the topmost task on its lines
// that has no framed creation. state is held (waiting for the creations it
// depends on), releasing (recorded as part of a release run that may be on the
// medium, not yet committed) or retired (never sent). DiscardLocal clears the
// table with the journal it indexes into. Created with IF NOT EXISTS on every
// start, like the other local-only tables; no schema version change.
const relayOwedDDL = `
CREATE TABLE IF NOT EXISTS relay_owed (
    event_id     TEXT PRIMARY KEY,
    seq          INTEGER NOT NULL DEFAULT 0,
    subject_uid  TEXT NOT NULL DEFAULT '',
    subject_node TEXT NOT NULL DEFAULT '',
    state        TEXT NOT NULL DEFAULT 'held' CHECK (state IN ('held', 'releasing', 'retired'))
);
CREATE INDEX IF NOT EXISTS idx_relay_owed_subject ON relay_owed(subject_uid);
CREATE INDEX IF NOT EXISTS idx_relay_owed_state_seq ON relay_owed(state, seq);
`
