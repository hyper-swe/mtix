// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package segment_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/relay/segment"
)

var errNoKey = errors.New("no key for that epoch")

// onlyEpoch returns a key source that holds key for one epoch.
func onlyEpoch(epoch uint16, key []byte) func(uint16) ([]byte, error) {
	return func(asked uint16) ([]byte, error) {
		if asked != epoch {
			return nil, errNoKey
		}
		return key, nil
	}
}

// TestScan_KeyForSelectsByTheHeadersKeyEpoch covers the per-epoch key of a
// scan (MTIX-64.26). testHeader names key epoch 2.
func TestScan_KeyForSelectsByTheHeadersKeyEpoch(t *testing.T) {
	data := buildSegment(t, testHeader(), testKey, "one", "two")
	epoch := testHeader().KeyEpoch
	other := bytes.Repeat([]byte{0x5a}, len(testKey))

	t.Run("the key of the header's epoch is used, not Key", func(t *testing.T) {
		res, err := segment.ScanAll(bytes.NewReader(data), segment.ScanOptions{
			Key: other, KeyFor: onlyEpoch(epoch, testKey),
		})
		require.NoError(t, err)
		require.False(t, res.Truncated)
		require.Equal(t, []string{"one", "two"}, payloadsOf(res.Records))
	})
	t.Run("a missing epoch is an error, also for an active segment", func(t *testing.T) {
		_, err := segment.ScanAll(bytes.NewReader(data), segment.ScanOptions{
			Key: testKey, KeyFor: onlyEpoch(epoch+1, testKey),
		})
		require.ErrorIs(t, err, errNoKey)
	})
	t.Run("an empty key is refused", func(t *testing.T) {
		_, err := segment.ScanAll(bytes.NewReader(data), segment.ScanOptions{KeyFor: onlyEpoch(epoch, nil)})
		require.ErrorIs(t, err, segment.ErrUnauthenticatedKey)
	})
	t.Run("an unauthenticated segment is refused", func(t *testing.T) {
		h := testHeader()
		h.Flags = 0
		plain := buildSegment(t, h, nil, "one")
		_, err := segment.ScanAll(bytes.NewReader(plain), segment.ScanOptions{KeyFor: onlyEpoch(epoch, nil)})
		require.ErrorIs(t, err, segment.ErrUnauthenticatedKey)
	})
}

// TestWriter_AnotherKeyEpochWithoutItsKeyIsRefused: a writer that holds only
// the current key refuses to read an older segment with it.
func TestWriter_AnotherKeyEpochWithoutItsKeyIsRefused(t *testing.T) {
	for _, tt := range []struct {
		name   string
		keyFor func(uint16) ([]byte, error)
	}{
		{"no key source", nil},
		{"a key source without that epoch", onlyEpoch(7, testKey)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeStream(t, dir, 0, "one", "two")
			cfg := writerConfig(dir)
			cfg.Key = bytes.Repeat([]byte{0x5a}, len(testKey))
			cfg.KeyEpoch = 2
			cfg.KeyFor = tt.keyFor

			_, err := segment.NewWriter(cfg)
			require.Error(t, err)
			require.Contains(t, err.Error(), "key epoch 1")
			require.NotErrorIs(t, err, segment.ErrPeerIDConflict)
			segs, _, err := segment.ListSegments(dir)
			require.NoError(t, err)
			require.Len(t, segs, 1, "nothing is written")
		})
	}
}

// TestWriter_NewPubEpochWithoutTheOldKey: a missing old key is passed over only
// in front of a newer publisher epoch, which starts at a declared base.
func TestWriter_NewPubEpochWithoutTheOldKey(t *testing.T) {
	for _, tt := range []struct {
		name     string
		onMedium uint16
		declared uint16
		opens    bool
	}{
		{"newer than the medium", 2, 3, true},
		{"the same epoch", 2, 2, false},
		{"older than the medium", 2, 1, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			old := writerConfig(dir)
			old.PubEpoch = tt.onMedium
			w, err := segment.NewWriter(old)
			require.NoError(t, err)
			_, err = w.Append([]byte("one"))
			require.NoError(t, err)
			require.NoError(t, w.Close())

			cfg := writerConfig(dir)
			cfg.Key = bytes.Repeat([]byte{0x5a}, len(testKey))
			cfg.KeyEpoch, cfg.PubEpoch, cfg.NextRS = 2, tt.declared, 1
			cfg.KeyFor = onlyEpoch(2, cfg.Key)
			w, err = segment.NewWriter(cfg)
			if !tt.opens {
				require.ErrorIs(t, err, errNoKey)
				segs, _, listErr := segment.ListSegments(dir)
				require.NoError(t, listErr)
				require.Len(t, segs, 1, "nothing is written")
				return
			}
			require.NoError(t, err)
			require.Equal(t, uint64(2), w.SegmentNo())
			require.Equal(t, uint64(1), w.NextRS())
			require.NoError(t, w.Close())
		})
	}
}
