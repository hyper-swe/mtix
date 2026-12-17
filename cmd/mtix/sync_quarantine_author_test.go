// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// TestRunSyncQuarantineList_Author_TextAndJSON: the list shows who wrote a
// retained event, so the operator knows whom to ask (MTIX-112.17.16.55). The
// author is foreign input: unsafe characters are escaped, in the table and in
// --json. An event without a readable author shows unknown.
func TestRunSyncQuarantineList_Author_TextAndJSON(t *testing.T) {
	const id = "0193fb00-0000-7000-8000-000000000001"
	tests := []struct {
		name, source, field, want string
	}{
		{"pulled event", "pull", `,"author_id":"peer-a"`, "peer-a"},
		{"held push event", "push", `,"author_id":"me"`, "me"},
		{"non-ASCII letters stay", "pull", `,"author_id":"renée"`, "renée"},
		{"unsafe characters", "pull", `,"author_id":"a\u001b[2J\u202eb\nc"`, `a\x1b[2J\u202eb\nc`},
		{"empty", "pull", `,"author_id":""`, "unknown"},
		{"blank", "pull", `,"author_id":"  "`, "unknown"},
		{"absent", "pull", ``, "unknown"},
		{"not a string", "pull", `,"author_id":7`, "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			initTestApp(t)
			require.NoError(t, app.store.WithTx(t.Context(), func(tx *sql.Tx) error {
				return sqlite.QuarantineEvent(t.Context(), tx, sqlite.QuarantinedEvent{
					EventID: id, Source: tt.source, RawEvent: `{"node_id":"TEST-3","op_type":"claim","lamport_clock":4` + tt.field + `}`,
					Reason: "why", FirstSeen: "2026-09-25T01:00:00Z", LastAttempt: "2026-09-25T02:00:00Z",
				})
			}))
			var text, js bytes.Buffer

			require.NoError(t, runSyncQuarantineList(t.Context(), &text))
			app.jsonOutput = true
			require.NoError(t, runSyncQuarantineList(t.Context(), &js))

			require.Regexp(t, regexp.MustCompile(`(?m)^`+service.QuarantineHandle(id)+`\s+"`+id+`"\s+TEST-3\s+claim\s+`+
				regexp.QuoteMeta(tt.want)+`\s+1\s+2026-09-25T01:00:00Z`), text.String())
			var rows []struct {
				Author string `json:"author"`
			}
			require.NoError(t, json.Unmarshal(js.Bytes(), &rows))
			require.Len(t, rows, 1)
			require.Equal(t, tt.want, rows[0].Author)
		})
	}
}

// TestUnloggedRepairText_NamesTheLinks: a re-created task has none of the links
// of the old one, so every text that gives the repair says to add them again,
// before the old task is deleted (MTIX-112.17.16.55).
func TestUnloggedRepairText_NamesTheLinks(t *testing.T) {
	for name, text := range map[string]string{
		"push side (doctor fix)": unloggedFix(sqlite.UnloggedSubject{NodeID: "TEST-1"}),
		"clone orphans":          cloneOrphanAction(),
		"pulled orphans":         pulledOrphanAction(),
	} {
		t.Run(name, func(t *testing.T) {
			create, links, del := strings.Index(text, "mtix create"), strings.Index(text, "mtix dep add"), strings.Index(text, "mtix delete")
			require.Positive(t, create)
			require.Greater(t, links, create)
			require.Greater(t, del, links)
		})
	}
}
