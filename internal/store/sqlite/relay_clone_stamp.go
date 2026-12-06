// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/relay/peerid"
)

// relayCloneStampPrefix keys the publisher epoch a snapshot stamped for one
// peer. It lives apart from relay_ingest_cursor on purpose: the cursor decides
// which records are applied and must move exactly as it did before snapshots
// stamped epochs, while the stamp only feeds the continuity check (MTIX-265).
const relayCloneStampPrefix = "meta.relay.clone_stamp_epoch."

// SeedRelayCloneCursor is what `relay clone` records for one peer: the cursor,
// persisted as base always wrote it (epoch 0, so the store advances it on the
// first poll), and the stamped epoch beside it. Both are written in ONE
// transaction, so a failure leaves neither (MTIX-265). The stamp is written only
// when the seed took effect, that is when the cursor now holds the seeded
// relay sequence; a re-clone onto a cursor already further along keeps the stamp
// that belongs to that cursor.
func (s *Store) SeedRelayCloneCursor(ctx context.Context, peerID string, rs uint64, epoch uint16) error {
	if !peerid.Valid(peerID) {
		return fmt.Errorf("seed relay clone cursor: peer id %q is malformed: %w", peerID, model.ErrInvalidInput)
	}
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		if advErr := advanceRelayIngestCursor(ctx, tx, peerID, RelayIngestPosition{RS: rs}); advErr != nil {
			return advErr
		}
		var held int64
		// Read the cursor back inside the transaction to learn whether the seed took effect.
		if qErr := tx.QueryRowContext(ctx, `SELECT rs FROM relay_ingest_cursor WHERE peer_id = ?`,
			peerID).Scan(&held); qErr != nil {
			return fmt.Errorf("read seeded cursor: %w", qErr)
		}
		// #nosec G115 -- held is a stored non-negative relay sequence.
		if uint64(held) != rs {
			return nil
		}
		// Upsert one meta row keyed by peer; the value is the stamped epoch.
		if _, exErr := tx.ExecContext(ctx, `INSERT INTO meta(key,value) VALUES (?,?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
			relayCloneStampPrefix+peerID, strconv.FormatUint(uint64(epoch), 10)); exErr != nil {
			return fmt.Errorf("write clone stamp: %w", exErr)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("seed relay clone cursor: %w", err)
	}
	return nil
}

// RelayCloneStampEpoch returns the epoch a snapshot stamped for a peer, or
// zero when none was stamped. A stored value outside the frame's range is
// refused rather than read as zero.
func (s *Store) RelayCloneStampEpoch(ctx context.Context, peerID string) (uint16, error) {
	if !peerid.Valid(peerID) {
		return 0, fmt.Errorf("relay clone stamp: peer id %q is malformed: %w", peerID, model.ErrInvalidInput)
	}
	var raw string
	// Read the stamped epoch for this peer, if a clone recorded one.
	err := s.readDB.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`,
		relayCloneStampPrefix+peerID).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("read relay clone stamp: %w", err)
	}
	v, convErr := strconv.ParseInt(raw, 10, 64)
	if convErr != nil {
		return 0, fmt.Errorf("relay clone stamp %q is not an integer: %w", raw, model.ErrInvalidInput)
	}
	return relayEpoch("clone stamp epoch", v)
}

// relayCloneJoinedKey is the meta row `relay clone` writes after the joiner
// handshake and before it imports anything (MTIX-291.1, FR-21 5.6). It is the
// local fact that lets later passes verify a record in Joiner mode; a failed
// Full check never selects that mode.
const relayCloneJoinedKey = "meta.relay.clone_joined"

// RecordRelayCloneJoined records that this store joined relayID by clone: one
// upsert in one transaction. Only `relay clone` import calls it.
func (s *Store) RecordRelayCloneJoined(ctx context.Context, relayID string) error {
	if relayID == "" {
		return fmt.Errorf("record relay clone joined: relay id is empty: %w", model.ErrInvalidInput)
	}
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		// Upsert the single clone-join marker row; the value is the relay id.
		_, exErr := tx.ExecContext(ctx, `INSERT INTO meta(key,value) VALUES (?,?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value`, relayCloneJoinedKey, relayID)
		return exErr
	})
	if err != nil {
		return fmt.Errorf("record relay clone joined: %w", err)
	}
	return nil
}

// ClearRelayCloneJoined removes the marker. Clone import calls it when the
// import fails before any cursor was seeded, so a marker never outlives a
// clone that imported nothing (MTIX-291.1 M2).
func (s *Store) ClearRelayCloneJoined(ctx context.Context) error {
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		// Drop the clone-join marker row; absent is fine.
		_, exErr := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, relayCloneJoinedKey)
		return exErr
	})
	if err != nil {
		return fmt.Errorf("clear relay clone joined: %w", err)
	}
	return nil
}

// RelayCloneJoined returns the relay id recorded by RecordRelayCloneJoined, or
// "" when none is recorded.
func (s *Store) RelayCloneJoined(ctx context.Context) (string, error) {
	var id string
	// Read the clone-join marker, if a clone recorded one.
	err := s.readDB.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`,
		relayCloneJoinedKey).Scan(&id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("read relay clone joined: %w", err)
	}
	return id, nil
}

// HasRelayCloneStamp reports whether any clone stamp row exists, which only
// SeedRelayCloneCursor writes: the legacy local fact that this store was
// created by `relay clone` (MTIX-265).
func (s *Store) HasRelayCloneStamp(ctx context.Context) (bool, error) {
	var n int
	// Count clone stamp rows; any row proves a clone import seeded this store.
	// The prefix is bound as a parameter with LIKE metacharacters escaped.
	err := s.readDB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM meta WHERE key LIKE ? ESCAPE '\'`,
		strings.NewReplacer(`\`, `\\`, `_`, `\_`, `%`, `\%`).Replace(relayCloneStampPrefix)+"%").Scan(&n)
	if err != nil {
		return false, fmt.Errorf("read relay clone stamp rows: %w", err)
	}
	return n > 0, nil
}
