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
const relayMetaCorruptRecovery = "relay data flow stops on every attached peer until relay.json is repaired (each store keeps its events); " +
	"restore relay.json in the relay directory from a known-good copy of the relay medium (a backup, or the copy another peer holds) " +
	"with its key_epochs history intact; never sort, delete or edit key_epochs entries, because that rewrites rotation history readers have crossed. " +
	"Then run `mtix sync doctor` to verify and `mtix sync relay tick` to resume"
