// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package relaygate_test

import (
	"os"
	"regexp"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

var publisherEpochRE = regexp.MustCompile(`publisher epoch (\d+)`)

// publisherEpoch reads the epoch `mtix sync relay status` reports for this peer.
func publisherEpoch(t *testing.T, p *cliPeer) int {
	t.Helper()
	m := publisherEpochRE.FindStringSubmatch(p.must("sync", "relay", "status"))
	require.Len(t, m, 2, "status names the publisher epoch")
	n, err := strconv.Atoi(m[1])
	require.NoError(t, err)
	return n
}

// restoreStore puts a backed-up store file back, as an operator restoring a
// project from backup does while mtix is not running.
func restoreStore(t *testing.T, p *cliPeer, backup []byte) {
	t.Helper()
	require.NoError(t, os.WriteFile(p.dbPath(), backup, 0o600))
}

// TestRelayGate_PublisherRestoreDiverged_RefusesThenResetPeerLosesNothing is
// FR-21 §11.8, the G1 named scenario (MTIX-64.9.2), driven through the real
// CLI: a publisher is restored from a backup taken before some of its published
// work, creates different work, and its next `relay tick` refuses with
// RELAY_PUBLISHER_DIVERGED and writes nothing. After `relay reset-peer` the
// publisher epoch has risen, and every post-restore event is in the journal of
// both readers, whose event-id sets are equal: nothing was lost silently.
//
// The two readers are a second and third project, each with its own store.
// Building blocks reused, not duplicated: the unit forms are
// internal/relay/publisher TestPublisherRestore_*; this is their gate form.
func TestRelayGate_PublisherRestoreDiverged_RefusesThenResetPeerLosesNothing(t *testing.T) {
	bin := buildMtix(t)
	origin, relay := startRelay(t, bin)
	readerB := joinByClone(t, bin, "reader-b", "fedcba9876543210", origin, relay)
	readerC := joinByClone(t, bin, "reader-c", "0f1e2d3c4b5a6978", origin, relay)

	backup, err := os.ReadFile(origin.dbPath())
	require.NoError(t, err)
	atBackup := origin.eventIDs()
	require.NotEmpty(t, atBackup)
	require.Equal(t, 1, publisherEpoch(t, origin))

	// Work published after the backup: the restore will forget it, the readers
	// will not. Annotations take no task number, so the restored publisher's
	// new work cannot collide with it by id.
	origin.must("comment", "TEST-1", "published before the restore, one")
	origin.must("comment", "TEST-1", "published before the restore, two")
	origin.tick()
	readerB.tick()
	readerC.tick()
	beforeRestoreB := readerB.eventIDs()
	require.Greater(t, len(beforeRestoreB), len(atBackup))

	restoreStore(t, origin, backup)
	origin.child("created after the restore")
	origin.must("comment", "TEST-1", "annotated after the restore")
	postRestore := missing(origin.eventIDs(), atBackup)
	require.Len(t, postRestore, 2, "two events exist only after the restore")

	t.Run("publishing refuses with the code and writes nothing", func(t *testing.T) {
		out := origin.tick()
		require.Contains(t, out, "RELAY_PUBLISHER_DIVERGED")
		require.Contains(t, out, "reset-peer", "the refusal names its recovery")
		require.Equal(t, 1, publisherEpoch(t, origin), "a refusal does not bump the epoch")
		readerB.tick()
		require.Equal(t, beforeRestoreB, readerB.eventIDs(), "a refused publish reached no reader")
	})

	t.Run("reset-peer bumps the epoch and republishes", func(t *testing.T) {
		out := origin.must("sync", "relay", "reset-peer")
		require.Contains(t, out, "publisher epoch bumped")
		require.Equal(t, 2, publisherEpoch(t, origin), "the new pub_epoch is one above the old")
	})

	t.Run("every post-restore event reaches every reader", func(t *testing.T) {
		for _, reader := range []*cliPeer{readerB, readerC} {
			out := reader.tick()
			require.NotContains(t, out, "quarantined", "the new epoch is accepted, not quarantined")
			require.Empty(t, missing(postRestore, reader.eventIDs()),
				"post-restore events absent from %s: a silent loss", reader.id)
			require.Contains(t, reader.titles(), "created after the restore")
		}
		require.Equal(t, readerB.eventIDs(), readerC.eventIDs(), "the readers hold identical event-id sets")
		require.Empty(t, missing(origin.eventIDs(), readerB.eventIDs()), "readers hold all of the publisher's events")
		require.Empty(t, missing(beforeRestoreB, readerC.eventIDs()), "readers keep what they had before the restore")
	})
}

// missing returns the members of want that are not in have.
func missing(want, have []string) []string {
	got := make(map[string]bool, len(have))
	for _, id := range have {
		got[id] = true
	}
	var out []string
	for _, id := range want {
		if !got[id] {
			out = append(out, id)
		}
	}
	return out
}
