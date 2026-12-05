// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package relaygate_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/keyring"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/relay/tick"
	"github.com/stretchr/testify/require"
)

// attackRig is an authenticated relay whose publisher has sealed one record
// per segment, with a reader that has not read anything yet.
type attackRig struct {
	g     gateRelay
	files []segment.File
}

func newAttackRig(t *testing.T, nodes int) attackRig {
	t.Helper()
	g := newGateRelay(t, publisherID, "fedcba9876543210")
	g.peers[0].MaxSegmentBytes = 1
	g.createNodes(t, 0, 1, nodes)
	g.pass(t, 0)
	files := g.segments(t, 0)
	require.Len(t, files, nodes)
	return attackRig{g: g, files: files}
}

// verdictOf runs one reader pass and returns the RELAY_* code the reader
// reported, whether as a returned error or as a stall.
func verdictOf(t *testing.T, g gateRelay) string {
	t.Helper()
	stack, err := tick.Open(g.peers[1])
	require.NoError(t, err)
	res, err := stack.Pass(t.Context())
	if err != nil {
		code := segment.CodeOf(err)
		require.NotEmpty(t, code, "refusal carries no RELAY_* code: %v", err)
		return code
	}
	require.NotEmpty(t, res.Ingest.Stalls, "the reader accepted the attack in silence")
	code := res.Ingest.Stalls[0].Code
	require.NotEmpty(t, code, "stall carries no RELAY_* code: %s", res.Ingest.Stalls[0].Reason)
	return code
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return b
}

func writeFile(t *testing.T, path string, b []byte) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, b, 0o600))
}

// securityCase is one attack on the shared medium and the named verdict the
// reader must give. apply may install a different reader state (a key).
type securityCase struct {
	name  string
	nodes int
	want  string
	// stored is how many events the reader may legitimately hold afterwards.
	stored int
	apply  func(t *testing.T, r *attackRig)
}

func securityCases() []securityCase {
	return []securityCase{
		{name: "foreign_dir_in_segment_namespace", nodes: 2, want: segment.CodeForeignEntry, stored: 0,
			apply: func(t *testing.T, r *attackRig) {
				require.NoError(t, os.Mkdir(filepath.Join(r.g.segDir(0), segment.FileName(3)), 0o700))
			}},
		{name: "bit_flip_in_sealed_record", nodes: 2, want: segment.CodeSegmentCorrupt, stored: 0,
			apply: func(t *testing.T, r *attackRig) {
				b := readFile(t, r.files[0].Path)
				b[segment.HeaderSize+segment.RecordHeaderSize+2] ^= 0x01
				writeFile(t, r.files[0].Path, b)
			}},
		{name: "valid_record_relocated_to_another_segment", nodes: 2, want: segment.CodeSegmentCorrupt, stored: 0,
			apply: func(t *testing.T, r *attackRig) {
				a, b := readFile(t, r.files[0].Path), readFile(t, r.files[1].Path)
				require.Equal(t, len(a), len(b), "records of equal size swap cleanly")
				copy(a[segment.HeaderSize:], b[segment.HeaderSize:])
				writeFile(t, r.files[0].Path, a)
			}},
		{name: "applied_segment_replayed_below_the_watermark", nodes: 3, want: segment.CodeGap, stored: 3,
			apply: func(t *testing.T, r *attackRig) {
				r.g.pass(t, 1) // the reader applies segments 1-3 and its watermark moves
				r.g.createNodes(t, 0, 4, 4)
				r.g.pass(t, 0)
				files := r.g.segments(t, 0)
				require.Len(t, files, 4)
				writeFile(t, files[3].Path, readFile(t, files[0].Path)) // segment 1 replayed in slot 4
			}},
		{name: "symlink_planted_in_place_of_segment", nodes: 2, want: segment.CodeSymlink, stored: 0,
			apply: func(t *testing.T, r *attackRig) {
				require.NoError(t, os.Remove(r.files[1].Path))
				require.NoError(t, os.Symlink(r.files[0].Path, r.files[1].Path))
			}},
		{name: "wrong_key_attached", nodes: 2, want: segment.CodeSegmentCorrupt, stored: 0,
			apply: func(t *testing.T, r *attackRig) {
				ring, err := keyring.Load(r.g.peers[0].KeysDir)
				require.NoError(t, err)
				epoch, key, err := ring.Current()
				require.NoError(t, err)
				wrong := bytes.Repeat([]byte{0xa7}, len(key))
				r.g.peers[1].KeysDir = t.TempDir()
				require.NoError(t, keyring.Write(r.g.peers[1].KeysDir, epoch, wrong))
			}},
	}
}

// TestRelayGate_SecurityRefusals_EachNamedError is the FR-21 §11.5 gate
// (MTIX-64.9.1): every hostile edit of the shared medium is refused with its
// own RELAY_* code, never a generic failure, and nothing the attacker touched
// reaches the store.
func TestRelayGate_SecurityRefusals_EachNamedError(t *testing.T) {
	for _, tc := range securityCases() {
		t.Run(tc.name, func(t *testing.T) {
			r := newAttackRig(t, tc.nodes)
			tc.apply(t, &r)
			require.Equal(t, tc.want, verdictOf(t, r.g))
			require.Len(t, r.g.storedNodes(t, 1, tc.nodes), tc.stored)
		})
	}
}

// TestRelayGate_SecurityRefusals_ReplayOfCurrentSegmentIsInertNotDoubleApplied
// covers the replay the reader tolerates by design: the segment it just
// finished, written again. Its records sit at or below the watermark, so they
// are skipped. The store, the event journal and the cursor must not move.
func TestRelayGate_SecurityRefusals_ReplayOfCurrentSegmentIsInertNotDoubleApplied(t *testing.T) {
	r := newAttackRig(t, 3)
	r.g.pass(t, 1)
	cursorBefore, err := r.g.sql(1).RelayIngestCursor(t.Context(), publisherID)
	require.NoError(t, err)
	r.g.createNodes(t, 0, 4, 4)
	r.g.pass(t, 0)
	files := r.g.segments(t, 0)
	require.Len(t, files, 4)
	writeFile(t, files[3].Path, readFile(t, files[2].Path))
	res := r.g.pass(t, 1)
	require.Empty(t, res.Ingest.Stalls)
	require.Len(t, r.g.storedNodes(t, 1, 4), 3, "the replayed segment must not apply anything new")
	rows, distinct := eventCounts(t, r.g, 1)
	require.Equal(t, 3, rows)
	require.Equal(t, rows, distinct)
	cursorAfter, err := r.g.sql(1).RelayIngestCursor(t.Context(), publisherID)
	require.NoError(t, err)
	require.Equal(t, cursorBefore, cursorAfter, "a replay must not move the watermark")
}

// TestRelayGate_NoAuthRelay_StallsOnMalformedInput is the same refusal bar on a
// relay with no MAC key: damage that CRC and framing can see still stalls the
// reader with a named code, and nothing past it applies.
func TestRelayGate_NoAuthRelay_StallsOnMalformedInput(t *testing.T) {
	cases := []struct {
		name   string
		offset int
		xor    byte
	}{
		{"record_magic_damaged", segment.HeaderSize, 0xff},
		{"length_prefix_above_cap", segment.HeaderSize + 7, 0xff},
		{"payload_bit_flipped", segment.HeaderSize + segment.RecordHeaderSize + 2, 0x01},
		{"crc_field_flipped", segment.HeaderSize + 16, 0x01},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader, files := publishPrefixStream(t)
			b := readFile(t, files[0].Path)
			b[tc.offset] ^= tc.xor
			writeFile(t, files[0].Path, b)
			res, err := tick.Run(t.Context(), nil, reader.stack.Ingestor)
			require.NoError(t, err)
			require.Len(t, res.Ingest.Stalls, 1)
			require.Equal(t, segment.CodeSegmentCorrupt, res.Ingest.Stalls[0].Code)
			checkStoredPrefix(t, reader, 0, tc.offset)
		})
	}
}
