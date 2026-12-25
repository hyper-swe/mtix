// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCheckVerifyJSON verifies which texts say one thing clearly (MTIX-368).
// The empty want means accepted.
func TestCheckVerifyJSON(t *testing.T) {
	for _, tc := range []struct{ name, text, want string }{
		{"empty object", `{}`, ""},
		{"white space around it", " {\"id\":\"T-1\"}\n", ""},
		{"names that only look alike", `{"id":"","ids":"","i d":""}`, ""},
		{"the same name in two objects", `{"a":{"x":1},"b":{"x":1},"c":[{"x":1},{"x":1}],"x":1}`, ""},
		{"null below the outer object", `{"a":{"x":null},"b":[null]}`, ""},
		{"a number too large for a float", `{"a":1e999}`, ""},
		{"twice", `{"id":"T-1","id":"T-1"}`, `"id" is given twice`},
		{"twice, not side by side", `{"id":"T-1","a":[{}],"id":"T-2"}`, `"id" is given twice`},
		{"twice in another case", `{"id":"T-1","Id":"T-2"}`, `"Id" is given twice`},
		{"twice, one with an escape", `{"id":"T-1","\u0069d":"T-2"}`, `"id" is given twice`},
		{"twice, one with a long s", `{"status":"ok","\u017ftatus":"ok"}`, "is given twice"},
		{"twice, one with a Kelvin sign", `{"ok":1,"o\u212a":1}`, "is given twice"},
		{"twice in an inner object", `{"a":{"x":1,"X":2}}`, `"X" is given twice`},
		{"twice in an object in a list", `{"a":[1,{"x":1,"x":1}]}`, `"x" is given twice`},
		{"null", `{"id":null}`, `"id" is null`},
		{"no text", ``, "unexpected end"},
		{"a second object", `{}{}`, "after top-level value"},
		{"null alone", `null`, "a JSON object is required"},
		{"a list", `[]`, "cannot unmarshal array"},
		{"not closed", `{"id":`, "unexpected end"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckVerifyJSON([]byte(tc.text))
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tc.want)
		})
	}
}
