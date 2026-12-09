// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// TestPullMovesSince_UnreadablePath_DoesNotHideFollowingMove pins MTIX-297: a
// hub display_path history row whose old or new value is not a readable id (SQL
// NULL, JSON null, an empty id, malformed or non-string JSON) is skipped, never
// reported as a move to or from the empty id, and the valid move recorded after
// it is still reported.
func TestPullMovesSince_UnreadablePath_DoesNotHideFollowingMove(t *testing.T) {
	cases := []struct {
		name  string
		value any
	}{
		{"JSON null", `null`},
		{"empty id", `""`},
		{"SQL NULL", nil},
		{"malformed JSON", `"MTIX-1`},
		{"non-string JSON", `123`},
		{"JSON object", `{}`},
	}
	for _, tc := range cases {
		for _, side := range []string{"old", "new"} {
			t.Run(tc.name+"/"+side, func(t *testing.T) {
				f := newHistoryFixture(t)
				ctx := t.Context()
				mark, err := f.s.PullMoveMark(ctx)
				require.NoError(t, err)

				var oldValue, newValue any = `"MTIX-1"`, `"MTIX-2"`
				if side == "old" {
					oldValue = tc.value
				} else {
					newValue = tc.value
				}
				_, err = f.db.ExecContext(ctx, `INSERT INTO task_history
					(entry_id, task_uid, ts, actor, origin, kind, field, old_value, new_value)
					VALUES ('unreadable', 'MTIX-2', ?, 'system', 'hub', 'change', 'display_path', ?, ?)`,
					historyTestTime, oldValue, newValue)
				require.NoError(t, err)
				_, err = f.db.ExecContext(ctx, `INSERT INTO task_history
					(entry_id, task_uid, ts, actor, origin, kind, field, old_value, new_value)
					VALUES ('valid', 'MTIX-4', ?, 'system', 'hub', 'change', 'display_path', '"MTIX-3"', '"MTIX-4"')`,
					historyTestTime)
				require.NoError(t, err)

				moves, err := f.s.PullMovesSince(ctx, mark)
				require.NoError(t, err)
				require.Equal(t, []sqlite.PullMove{{OldID: "MTIX-3", NewID: "MTIX-4"}}, moves)
			})
		}
	}
}
