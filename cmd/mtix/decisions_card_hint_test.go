// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The answer command stays on one line when it fits, and otherwise is printed
// so that a copy of its lines still runs as one command.
func TestCardAnswerHint_EachWidth_FitsAndStaysRunnable(t *testing.T) {
	const command = "mtix decisions show d-7f3a91c2"
	cases := map[string]struct {
		width        int
		viewer, want string
	}{
		"one line": {80, "june", "Answer at a terminal: " + command + " --as june\n"},
		"no viewer, narrow": {40, "",
			"Answer at a terminal:\n  " + command + "\n"},
		"viewer on the command line": {40, "al",
			"Answer at a terminal:\n  " + command + " --as al\n"},
		"viewer continued": {40, "founder-long-id",
			"Answer at a terminal:\n  " + command + " \\\n    --as founder-long-id\n"},
		"id of 31 stays beside its flag": {40, strings.Repeat("a", 31),
			"Answer at a terminal:\n  " + command + " \\\n    --as " + strings.Repeat("a", 31) + "\n"},
		"id of 32 stands alone": {40, strings.Repeat("a", 32),
			"Answer at a terminal:\n  " + command + " \\\n    --as \\\n      " + strings.Repeat("a", 32) + "\n"},
		"id of 64 stands alone": {40, strings.Repeat("a", 64),
			"Answer at a terminal:\n  " + command + " \\\n    --as \\\n      " + strings.Repeat("a", 64) + "\n"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var b strings.Builder
			cardWriter{w: &b, st: textStyle{width: tc.width}}.answerHint("d-7f3a91c2", tc.viewer)
			assert.Equal(t, tc.want, b.String())
			assertFits(t, b.String(), tc.width)
		})
	}
}
