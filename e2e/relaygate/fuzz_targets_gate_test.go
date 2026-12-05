// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package relaygate_test

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/keyring"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/stretchr/testify/require"
)

// fuzzTargetsIn returns the names of the Fuzz functions that take *testing.F.
func fuzzTargetsIn(t *testing.T, path string) map[string]bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	require.NoError(t, err)
	out := map[string]bool{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Fuzz") || len(fn.Type.Params.List) != 1 {
			continue
		}
		if star, isStar := fn.Type.Params.List[0].Type.(*ast.StarExpr); isStar {
			if sel, isSel := star.X.(*ast.SelectorExpr); isSel && sel.Sel.Name == "F" {
				out[fn.Name.Name] = true
			}
		}
	}
	return out
}

// scanSegment walks one segment through Scanner.Next, returning the relay
// sequences it delivered and the scanner's verdict.
func scanSegment(t *testing.T, raw []byte, key []byte, sealed bool) (delivered []uint64, sc *segment.Scanner) {
	t.Helper()
	sc, err := segment.NewScanner(bytes.NewReader(raw), segment.ScanOptions{Sealed: sealed, Key: key})
	require.NoError(t, err)
	for sc.Next() {
		delivered = append(delivered, sc.Record().RS)
	}
	return delivered, sc
}

// TestRelayGate_FuzzTargetsExist_AndSeedCorpusRuns is FR-21 §11.10
// (MTIX-64.9.2). The parsers read a directory other software can write to, so
// the gate requires that the fuzz targets exist and that their seed corpora,
// run as plain tests, pass; and that the scanner built on those parsers gives
// the verdicts §5.4 requires on the very shapes the seeds contain. The fuzz run
// itself belongs to MTIX-64.9.4.
func TestRelayGate_FuzzTargetsExist_AndSeedCorpusRuns(t *testing.T) {
	segDir := filepath.Join("..", "..", "internal", "relay", "segment")

	t.Run("the fuzz targets exist", func(t *testing.T) {
		targets := fuzzTargetsIn(t, filepath.Join(segDir, "fuzz_test.go"))
		for _, name := range []string{"FuzzParseRecord", "FuzzParseHeader", "FuzzScanSegment"} {
			require.True(t, targets[name], "%s must exist in internal/relay/segment/fuzz_test.go", name)
		}
	})

	t.Run("the seed corpora pass as plain tests", func(t *testing.T) {
		root := goOutput(t, ".", "list", "-m", "-f", "{{.Dir}}")
		out := goRun(t, root, "test", "-count=1", "-v",
			"-run", "^(FuzzParseRecord|FuzzParseHeader|FuzzScanSegment)$", "./internal/relay/segment/")
		for _, name := range []string{"FuzzParseRecord", "FuzzParseHeader", "FuzzScanSegment"} {
			seeds := regexp.MustCompile(`--- PASS: `+name+`/`).FindAllString(out, -1)
			require.NotEmpty(t, seeds, "%s ran no seed corpus entries:\n%s", name, out)
			require.NotContains(t, out, "--- FAIL: "+name)
		}
	})

	t.Run("the scanner gives the section 5.4 verdict on each seed shape", func(t *testing.T) {
		key := bytes.Repeat([]byte{0x5a}, keyring.MinKeyBytes)
		h := segment.Header{FormatVersion: segment.FormatVersion, Flags: segment.FlagAuthenticated,
			PeerID: "0123456789abcdef", SegmentNo: 1, FirstRS: 1, KeyEpoch: 1, PubEpoch: 1}
		raw, err := h.MarshalBinary()
		require.NoError(t, err)
		for i, payload := range []string{"one", "two", "three"} {
			raw, err = segment.AppendRecord(raw, h, uint64(i)+1, []byte(payload), key)
			require.NoError(t, err)
		}
		torn := raw[:len(raw)-1]
		flipped := bytes.Clone(raw)
		flipped[len(flipped)-1] ^= 0xff

		tests := []struct {
			name       string
			data       []byte
			sealed     bool
			wantRS     []uint64
			wantErr    bool
			wantTorn   bool
			wantOffset int
		}{
			{"whole sealed segment", raw, true, []uint64{1, 2, 3}, false, false, len(raw)},
			{"torn active tail is an append in flight", torn, false, []uint64{1, 2}, false, true, 0},
			{"torn sealed tail is damage", torn, true, []uint64{1, 2}, true, false, 0},
			{"corrupt payload in a sealed segment is damage", flipped, true, []uint64{1, 2}, true, false, 0},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				got, sc := scanSegment(t, tt.data, key, tt.sealed)
				require.Equal(t, tt.wantRS, got)
				require.Equal(t, tt.wantErr, sc.Err() != nil, "verdict %v", sc.Err())
				require.Equal(t, tt.wantTorn, sc.Truncated())
				if tt.wantErr {
					require.Equal(t, "RELAY_SEGMENT_CORRUPT", segment.CodeOf(sc.Err()))
				}
				if tt.wantOffset != 0 {
					require.Equal(t, tt.wantOffset, sc.Offset())
				}
			})
		}
	})
}
