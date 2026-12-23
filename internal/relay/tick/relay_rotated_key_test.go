// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package tick_test

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/relay/keyring"
	"github.com/hyper-swe/mtix/internal/relay/lifecycle"
	"github.com/hyper-swe/mtix/internal/relay/publisher"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/relay/tick"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// errAdvance is the failure advanceFails reports.
var errAdvance = errors.New("the cursor did not move")

// advanceFails is a store whose push cursor does not move.
type advanceFails struct{ *sqlite.Store }

func (advanceFails) AdvanceRelayPushCursor(context.Context, int64, uint64) error {
	return errAdvance
}

// rotateKey does what `mtix sync relay rotate-key` does, with a new random key.
func (r *relayRig) rotateKey(t *testing.T) {
	t.Helper()
	pos, err := r.store.RelayPushCursor(context.Background())
	require.NoError(t, err)
	_, err = lifecycle.RotateKey(lifecycle.RotateRequest{
		RelayDir: r.relayDir, KeysDir: r.keysDir,
		FromRSByPeer: map[string]uint64{peerA: pos.NextRS}, Rand: rand.Reader,
	})
	require.NoError(t, err)
}

// pass opens a stack, as a new process does, and runs one pass.
func (r *relayRig) pass(t *testing.T, cfg tick.StackConfig) (tick.Result, error) {
	t.Helper()
	stack, err := tick.Open(cfg)
	require.NoError(t, err)
	return stack.Pass(context.Background())
}

// withoutOldKey returns the configuration of a peer that holds only the key
// of epoch 2.
func (r *relayRig) withoutOldKey(t *testing.T) tick.StackConfig {
	t.Helper()
	ring, err := keyring.Load(r.keysDir)
	require.NoError(t, err)
	newKey, err := ring.For(2)
	require.NoError(t, err)
	cfg := r.config()
	cfg.KeysDir = filepath.Join(t.TempDir(), "keys")
	require.NoError(t, keyring.Write(cfg.KeysDir, 2, newKey))
	return cfg
}

// ownHeaders returns the headers of peer A's segments in stream order. A
// header carries no MAC, so no key is needed to read it.
func (r *relayRig) ownHeaders(t *testing.T) []segment.Header {
	t.Helper()
	segs, _, err := segment.ListSegments(
		filepath.Join(r.relayDir, tick.PeersDirName, peerA, tick.SegmentsDirName))
	require.NoError(t, err)
	headers := make([]segment.Header, 0, len(segs))
	for _, s := range segs {
		raw, err := os.ReadFile(s.Path)
		require.NoError(t, err)
		h, err := segment.ParseHeader(raw)
		require.NoError(t, err)
		headers = append(headers, h)
	}
	return headers
}

// requireReaderHas runs one pass of a fresh reader that holds every key and
// requires each task to arrive with nothing stalled. It returns how many
// events the reader applied.
func (r *relayRig) requireReaderHas(t *testing.T, ids ...string) int {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.New(filepath.Join(t.TempDir(), "reader.db"), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	stack, err := tick.Open(tick.StackConfig{
		Store: st, RelayDir: r.relayDir, KeysDir: r.keysDir, PeerID: peerB, Logger: slog.Default(),
	})
	require.NoError(t, err)
	res, err := stack.Pass(ctx)
	require.NoError(t, err)
	require.Empty(t, res.Ingest.Stalls, "the stream stays contiguous across the rotation")
	for _, id := range ids {
		_, err := st.GetNode(ctx, id)
		require.NoError(t, err, id)
	}
	return res.Ingest.Applied
}

// TestRotatedKey_PublisherContinuesItsStream: after a rotation the publisher
// continues after its last record (MTIX-64.26, FR-21 §8.2).
func TestRotatedKey_PublisherContinuesItsStream(t *testing.T) {
	r := newRelay(t, true)
	r.journal(t, 2)
	_, err := r.pass(t, r.config())
	require.NoError(t, err)

	r.rotateKey(t)
	r.journal(t, 1)
	res, err := r.pass(t, r.config())
	require.NoError(t, err, "a rotation must not stop this peer from publishing")
	require.Equal(t, 1, res.Published)

	headers := r.ownHeaders(t)
	require.Len(t, headers, 2, "the new key epoch opens a fresh segment")
	require.Equal(t, uint16(1), headers[0].KeyEpoch)
	require.Equal(t, uint16(2), headers[1].KeyEpoch)
	require.Equal(t, uint64(3), headers[1].FirstRS, "relay sequences continue")
	require.Equal(t, 3, r.requireReaderHas(t, "PROJ-1", "PROJ-2", "PROJ-3"), "every event once")
}

// TestRotatedKey_TailCheckStillSeesARestoredJournal pins the §5.7 check
// across a rotation.
func TestRotatedKey_TailCheckStillSeesARestoredJournal(t *testing.T) {
	r := newRelay(t, true)
	r.journal(t, 2)
	_, err := r.pass(t, r.config())
	require.NoError(t, err)
	r.rotateKey(t)

	restored, err := sqlite.New(filepath.Join(t.TempDir(), "restored.db"), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = restored.Close() })
	r.store, r.made = restored, 0
	r.journal(t, 1)

	_, err = r.pass(t, r.config())
	require.ErrorIs(t, err, publisher.ErrPublisherDiverged)
	require.Len(t, r.ownHeaders(t), 1, "nothing is published over consumed relay sequences")
}

// TestRotatedKey_UnrecordedRecordsAreAdopted: records past the cursor are
// adopted after a rotation and reach the reader once (FR-21 §6.2).
func TestRotatedKey_UnrecordedRecordsAreAdopted(t *testing.T) {
	r := newRelay(t, true)
	r.journal(t, 2)
	crashed := r.config()
	crashed.Store = advanceFails{r.store}
	_, err := r.pass(t, crashed)
	require.ErrorIs(t, err, errAdvance)

	r.rotateKey(t)
	r.journal(t, 1)
	res, err := r.pass(t, r.config())
	require.NoError(t, err)
	require.Equal(t, 1, res.Published, "the two records on the medium are adopted")
	require.Equal(t, uint64(3), r.ownHeaders(t)[1].FirstRS)
	require.Equal(t, 3, r.requireReaderHas(t, "PROJ-1", "PROJ-2", "PROJ-3"), "every event once")
}

// TestRotatedKey_AdoptionReadsAllOwnSegments: adoption covers the own
// segments of both key epochs.
func TestRotatedKey_AdoptionReadsAllOwnSegments(t *testing.T) {
	r := newRelay(t, true)
	r.journal(t, 2)
	crashed := r.config()
	crashed.Store = advanceFails{r.store}
	_, err := r.pass(t, crashed)
	require.ErrorIs(t, err, errAdvance)

	r.rotateKey(t)
	r.journal(t, 1)
	_, err = r.pass(t, crashed)
	require.ErrorIs(t, err, errAdvance)
	require.Len(t, r.ownHeaders(t), 2, "the new epoch's segment was created before the second crash")

	res, err := r.pass(t, r.config())
	require.NoError(t, err)
	require.Equal(t, 1, res.Published)
	require.Equal(t, 3, r.requireReaderHas(t, "PROJ-1", "PROJ-2", "PROJ-3"), "every event once")
}

// TestRotatedKey_PartialNewSegmentIsReplaced: a partial header of the newest
// segment is replaced and publishing continues (FR-21 §5.5).
func TestRotatedKey_PartialNewSegmentIsReplaced(t *testing.T) {
	r := newRelay(t, true)
	r.journal(t, 2)
	_, err := r.pass(t, r.config())
	require.NoError(t, err)
	r.rotateKey(t)

	h := r.ownHeaders(t)[0]
	h.SegmentNo, h.FirstRS, h.KeyEpoch = 2, 3, 2
	raw, err := h.MarshalBinary()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(r.relayDir, tick.PeersDirName, peerA,
		tick.SegmentsDirName, segment.FileName(2)), raw[:segment.HeaderSize/2], 0o600))

	r.journal(t, 1)
	res, err := r.pass(t, r.config())
	require.NoError(t, err)
	require.Equal(t, 1, res.Published)
	headers := r.ownHeaders(t)
	require.Len(t, headers, 2, "the partial segment is replaced")
	require.Equal(t, uint64(3), headers[1].FirstRS)
	require.Equal(t, 3, r.requireReaderHas(t, "PROJ-1", "PROJ-2", "PROJ-3"), "every event once")
}

// TestRotatedKey_RepublishFindsARecordOfTheOldEpoch is the §6.8 repair of a
// position published before the rotation.
func TestRotatedKey_RepublishFindsARecordOfTheOldEpoch(t *testing.T) {
	r := newRelay(t, true)
	r.journal(t, 2)
	_, err := r.pass(t, r.config())
	require.NoError(t, err)
	r.rotateKey(t)

	stack, err := tick.Open(r.config())
	require.NoError(t, err)
	n, err := stack.Publisher.RepublishFrom(context.Background(), 2)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	r.requireReaderHas(t, "PROJ-1", "PROJ-2")
}

// TestRotatedKey_WithoutTheOldKeyNothingIsPublished: without the old key
// publishing is refused, the refusal names the missing key, and it ends once
// the key is back.
func TestRotatedKey_WithoutTheOldKeyNothingIsPublished(t *testing.T) {
	ctx := context.Background()
	r := newRelay(t, true)
	r.journal(t, 2)
	_, err := r.pass(t, r.config())
	require.NoError(t, err)
	before, err := r.store.RelayPushCursor(ctx)
	require.NoError(t, err)
	r.rotateKey(t)
	r.journal(t, 1)

	pruned := r.withoutOldKey(t)
	_, err = r.pass(t, pruned)
	require.ErrorIs(t, err, keyring.ErrKeyAbsent)
	require.NotErrorIs(t, err, segment.ErrPeerIDConflict)
	require.Contains(t, err.Error(), "install the key file of epoch 1", "the refusal names the epoch and the next step")
	require.Contains(t, err.Error(), "mtix sync relay reset-peer")
	stack, err := tick.Open(pruned)
	require.NoError(t, err)
	_, err = stack.Publisher.RepublishFrom(ctx, 1)
	require.ErrorIs(t, err, keyring.ErrKeyAbsent, "republish names the missing key too")
	require.Len(t, r.ownHeaders(t), 1, "no segment is opened")
	after, err := r.store.RelayPushCursor(ctx)
	require.NoError(t, err)
	require.Equal(t, before, after, "the cursor does not move")

	res, err := r.pass(t, r.config())
	require.NoError(t, err)
	require.Equal(t, 1, res.Published)
}

// TestRotatedKey_ResetPeerWorksWithoutTheOldKey keeps the way out for a peer
// whose old key is lost for good: a new publisher epoch starts at the
// declared base and does not need the end of the old one.
func TestRotatedKey_ResetPeerWorksWithoutTheOldKey(t *testing.T) {
	ctx := context.Background()
	r := newRelay(t, true)
	r.journal(t, 2)
	_, err := r.pass(t, r.config())
	require.NoError(t, err)
	r.rotateKey(t)

	stack, err := tick.Open(r.withoutOldKey(t))
	require.NoError(t, err)
	require.NoError(t, stack.Publisher.ResetPeer(ctx, 0, 1))
	n, err := stack.Publisher.PublishPending(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, n)

	headers := r.ownHeaders(t)
	require.Len(t, headers, 2)
	require.Equal(t, uint16(2), headers[1].PubEpoch)
	require.Equal(t, uint16(2), headers[1].KeyEpoch)
	require.Equal(t, uint64(1), headers[1].FirstRS)
}
