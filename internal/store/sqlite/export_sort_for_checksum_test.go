// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// MTIX-2.3.2.3.1: the canonical order of the dependencies the export checksum
// hashes is total, so the checksum does not depend on how the dependencies were
// read. Written red-first.
package sqlite

import (
	"fmt"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"
)

// Dependencies of one pair of nodes that differ only in type are ordered by type
// whatever order they arrive in, over more elements than sort.Slice orders
// stably (it is unstable above 12): ascending, descending and scattered input.
func TestSortForChecksum_DependenciesTiedOnTheirEndsAreOrderedByType(t *testing.T) {
	const types = 41
	var want []exportDep
	for i := 0; i < types; i++ {
		want = append(want, exportDep{FromID: "A-1", ToID: "A-2", DepType: fmt.Sprintf("type-%02d", i), CreatedAt: "2026-01-01T00:00:00Z"})
	}
	want = append(want, exportDep{FromID: "A-1", ToID: "A-3", DepType: "blocks"}, exportDep{FromID: "A-0", ToID: "A-9", DepType: "blocks"})
	sort.SliceStable(want, func(i, j int) bool { // the reference order, by the whole key
		a, b := want[i], want[j]
		return a.FromID+"\x00"+a.ToID+"\x00"+a.DepType < b.FromID+"\x00"+b.ToID+"\x00"+b.DepType
	})
	arrivals := map[string]func(i, n int) int{
		"ascending":  func(i, _ int) int { return i },
		"descending": func(i, n int) int { return n - 1 - i },
		"scattered":  func(i, n int) int { return (i * 17) % n }, // n is 43, prime: a permutation
	}
	for name, at := range arrivals {
		t.Run(name, func(t *testing.T) {
			deps := make([]exportDep, len(want))
			for i := range deps {
				deps[i] = want[at(i, len(want))]
			}
			sortForChecksum(nil, deps)
			require.Equal(t, want, deps)
		})
	}
}
