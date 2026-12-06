// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

// relayGapRecovery is the recovery for a segment missing from a peer's stream
// (MTIX-265). `republish` and `reset-peer` cannot clear it: they append after
// the hole, and the reader stops at the hole before reaching them.
const relayGapRecovery = "restore the missing segment file from a backup of the relay medium (the next poll resumes by itself); " +
	"otherwise ask the user, then rejoin as a new peer in a new project from a snapshot exported by a project already past the hole " +
	"(`mtix sync relay status --json` there shows the peer's ingested_rs at or beyond the last missing sequence) or by the peer that published the stream, if its own store still holds the events it published " +
	"(the mtix-sync skill's refused-clone row has the steps). " +
	"A snapshot from the stalled project stalls again; if no such project exists only restoring the file recovers it. " +
	"`mtix sync relay republish` does not clear a gap"

// relaySegmentCorruptRecovery is the operator recovery for a sealed segment
// the reader refuses (FR-21 section 5.4, MTIX-265.1). Only a recovery a test
// proves is offered (internal/relay/tick/relay_gap_recovery_test.go): the
// original file restored heals on the next poll. Republish and reset-peer
// write after the damaged segment and the reader stops at it first, and a new
// project cloned from any snapshot reads the damaged file from segment 0 and
// stops there again, so none of them is offered as a cure.
const relaySegmentCorruptRecovery = "restore the original segment file from a backup of the relay medium (the next poll resumes by itself); " +
	"in this build nothing else recovers a damaged segment that stays on the medium, so if no backup exists tell the user and do not delete or hand-edit segment files. " +
	"`mtix sync relay republish` and `reset-peer` do not clear a damaged segment, and a new project cloned from a snapshot stops at it again"

// relayMetaCorruptRecovery is the operator recovery for a refused
// relay.json (FR-21 section 5.6, MTIX-291). mtix never repairs the
// record itself: sorting key_epochs would rewrite rotation history that
// readers have already crossed, so the only safe recovery is a known-good
// copy with the history intact.
//
// A peer that holds a verified copy (MTIX-291.1) keeps moving data from it
// while relay.json is refused; a peer without one stops until it is repaired.
const relayMetaCorruptRecovery = "a peer that holds a verified copy keeps moving relay data from it while relay.json is refused; " +
	"a peer without one stops until relay.json is repaired (each store keeps its events). " + relayMetaFallbackRecovery

// relayMetaFallbackRecovery is the shared restore text for a refused
// relay.json on the medium (FR-21 5.6, MTIX-291.1). mtix never repairs the
// record itself: sorting key_epochs would rewrite rotation history readers
// have crossed.
const relayMetaFallbackRecovery = "restore relay.json in the relay directory from a backup of the relay medium, " +
	"or by installing .mtix/relay/relay.verified.json from the attached peer whose mtix sync relay status shows the highest key epoch " +
	"as relay.json with mode 0644 (move the refused file aside, never delete it); " +
	"never sort, delete or edit key_epochs entries. Then run mtix sync doctor until this row passes"

// relayMetaLegacyRecovery is the fix for a peer with no verified copy whose
// relay.json is refused.
const relayMetaLegacyRecovery = "restore relay.json as follows: " + relayMetaFallbackRecovery +
	"; then run mtix sync relay tick; it records the verified copy"

// relayMetaReinitRecovery is the fix when the relay at the bound directory
// has another relay id than this peer's copy.
const relayMetaReinitRecovery = "if the new relay was created on purpose at this directory, run mtix sync relay attach <dir> " +
	"(a clone-joined peer: mtix sync relay clone into a new, empty store); otherwise relay.json was replaced: restore the old relay: " +
	relayMetaFallbackRecovery

// relayMetaMovedRecovery is the fix when this peer's copy is bound to another directory.
const relayMetaMovedRecovery = "this peer's verified copy is bound to another directory. " +
	"Point sync.relay.dir back at it (mtix config set sync.relay.dir <bound dir>), or, if the relay moved, " +
	"restore relay.json there from the highest-epoch copy and run mtix sync relay tick; it rebinds after the handshake passes"

// relayMetaWrongCopyRecovery is the fix when the medium validates but this
// peer's copy of the same relay id disagrees with it.
const relayMetaWrongCopyRecovery = "if mtix sync relay status on other attached peers shows the medium's relay.json, this peer's copy is wrong: " +
	"move .mtix/relay/relay.verified.json and .mtix/relay/relay.verified.bind.json aside (never delete them), " +
	"then run mtix sync relay tick; it records a fresh copy after the handshake. Otherwise restore relay.json as follows: " +
	relayMetaFallbackRecovery

// relayMetaVerifyFailedRecovery is the fix when a peer without a copy could not
// record one because the handshake failed.
const relayMetaVerifyFailedRecovery = "compare relay_id and projects in mtix sync relay status --json on this peer with an attached peer whose relay record row passes. " +
	"If the medium's relay.json is wrong, restore it: " + relayMetaFallbackRecovery + ", then run mtix sync relay tick. " +
	"If this store's first event differs from the relay's, this store is a different project: stop syncing it and run mtix sync relay clone into a new, empty store"

// relayKeyRetention is the old-key retention rule printed after rotate-key
// (MTIX-291.1 N10).
const relayKeyRetention = "Keep key epoch %d installed on every peer until every peer's mtix sync relay status shows key epoch %d " +
	"and pruning has passed the last frame signed under epoch %d; a peer without the new key keeps signing under %d."
