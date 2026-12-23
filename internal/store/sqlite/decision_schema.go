// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

// decisionDDL is additive for stores shared with older writers (ADR-008 §3.3).
// No reader uses decision_index.state to determine current state. It stays
// at its initial value; readers fold the journal instead.
const decisionDDL = `
-- Retain every event, including echoes and orphan replies.
CREATE TABLE IF NOT EXISTS decision_events (
    event_id TEXT PRIMARY KEY NOT NULL,
    decision_id TEXT,
    kind TEXT,
    author TEXT NOT NULL,
    request_key TEXT,
    payload_sha256 TEXT,
    journal_rowid INTEGER NOT NULL
);
-- Group echoes without enforcing uniqueness.
CREATE INDEX IF NOT EXISTS decision_echo ON decision_events(author, request_key);
-- Find all events for one request.
CREATE INDEX IF NOT EXISTS decision_target ON decision_events(decision_id);

-- Materialize immutable request fields and slots for the decision fold.
CREATE TABLE IF NOT EXISTS decision_index (
    decision_id TEXT PRIMARY KEY NOT NULL,
    short_id TEXT NOT NULL,
    asker TEXT NOT NULL,
    addressee TEXT,
    key TEXT,
    category TEXT,
    state TEXT NOT NULL,
    pinned_answer_id TEXT,
    outcome_id TEXT,
    flags TEXT NOT NULL DEFAULT '[]',
    deadline TEXT,
    raised_at TEXT,
    invalid_reason TEXT
);
-- List cards by recipient and state.
CREATE INDEX IF NOT EXISTS decision_recipient ON decision_index(addressee, state);
-- Resolve reusable askers' keys.
CREATE INDEX IF NOT EXISTS decision_asker_key ON decision_index(asker, key);
-- Dated requests precede unknown ages.
CREATE INDEX IF NOT EXISTS decision_age ON decision_index(state, raised_at DESC);

-- Keep one scan position across the entire journal.
CREATE TABLE IF NOT EXISTS decision_index_meta (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    projector_version INTEGER NOT NULL,
    watermark_rowid INTEGER NOT NULL,
    watermark_event_id TEXT,
    rebuilt_at TEXT
);
-- A fresh install starts at the current projector version (keep equal to
-- decisionProjectorVersion; a test pins it). A MISSING row is the rebuild signal.
INSERT OR IGNORE INTO decision_index_meta(id, projector_version, watermark_rowid) VALUES (1, 3, 0);

-- Keep the writer's local identity across rebuilds.
CREATE TABLE IF NOT EXISTS decision_local_writes (
    event_id TEXT PRIMARY KEY NOT NULL,
    written_as TEXT NOT NULL,
    written_at TEXT NOT NULL
);
` + decisionProofDDL + `
-- Record arrivals independently of the mutable journal position.
CREATE TABLE IF NOT EXISTS decision_first_seen (
    event_id TEXT PRIMARY KEY NOT NULL,
    seen_at TEXT NOT NULL
);
-- Baseline remains unknown until catch-up.
CREATE TABLE IF NOT EXISTS decision_local_meta (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    baseline_at TEXT
);
-- Create the singleton even for an empty replica.
INSERT OR IGNORE INTO decision_local_meta(id) VALUES (1);

-- Keep viewer acknowledgements across rebuilds.
CREATE TABLE IF NOT EXISTS decision_acks (
    decision_id TEXT NOT NULL,
    by_author TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('closed', 'attention', 'set_aside')),
    acked_at TEXT NOT NULL,
    PRIMARY KEY (decision_id, by_author, kind)
);
-- Hold immutable raise-time ticket references, nearest ancestor first.
CREATE TABLE IF NOT EXISTS decision_ticket_refs (
    ref_uid TEXT,
    ref_path TEXT,
    decision_id TEXT NOT NULL,
    idx INTEGER NOT NULL,
    PRIMARY KEY (decision_id, idx)
);
-- Locate affected requests by deleted UID.
CREATE INDEX IF NOT EXISTS decision_ref_uid ON decision_ticket_refs(ref_uid);
-- Locate affected requests by deleted path.
CREATE INDEX IF NOT EXISTS decision_ref_path ON decision_ticket_refs(ref_path);

-- Older writers also execute these local triggers. Mark changes invisible to the
-- rowid witness and decision-event anti-join without copying mutable journal data.
CREATE TRIGGER IF NOT EXISTS decision_delete_removed AFTER DELETE ON sync_events
WHEN OLD.op_type='delete' BEGIN
    UPDATE decision_index_meta SET projector_version=0 WHERE id=1 AND projector_version<>0;
END;
CREATE TRIGGER IF NOT EXISTS decision_delete_changed AFTER UPDATE OF uid,node_id,payload ON sync_events
WHEN OLD.op_type='delete' AND (coalesce(NEW.uid,'')<>coalesce(OLD.uid,'')
    OR NEW.payload IS NOT OLD.payload OR (NEW.node_id<>OLD.node_id AND
    CASE WHEN json_valid(OLD.payload) THEN json_extract(OLD.payload,'$.path') END IS NULL)) BEGIN
    UPDATE decision_index_meta SET projector_version=0 WHERE id=1 AND projector_version<>0;
END;
-- A legacy restored-mail upgrade may overwrite a decision under the same event ID.
CREATE TRIGGER IF NOT EXISTS decision_comment_changed AFTER UPDATE OF payload ON sync_events
WHEN OLD.op_type='comment' AND NEW.payload IS NOT OLD.payload AND
    EXISTS(SELECT 1 FROM decision_events WHERE event_id=OLD.event_id) BEGIN
    UPDATE decision_index_meta SET projector_version=0 WHERE id=1 AND projector_version<>0;
END;
`
