// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

// TestDoctor_DecisionsLegacy_SkipsDeletedTickets checks deletion under
// MTIX-219.22 (like structured cards, ADR-008 section 3.4): a legacy comment
// on a ticket deleted inside the window does not count in the row.
func TestDoctor_DecisionsLegacy_SkipsDeletedTickets(t *testing.T) {
	initTestApp(t)
	kept := createShowNode(t, "kept")
	gone := createShowNode(t, "gone")
	now := time.Now().UTC()
	addLegacyComment(t, "k1", kept, "writer-a", "owner", "DECISION NEEDED: kept?", now.Add(-2*time.Hour))
	addLegacyComment(t, "g1", gone, "writer-b", "owner", "DECISION NEEDED: gone?", now.Add(-2*time.Hour))
	require.NoError(t, app.store.DeleteNode(t.Context(), gone, false, "writer-b"))

	row, out := legacyDoctorRows(t)
	require.NotNil(t, row, out)
	assert.Contains(t, row.Detail, `1 addressed "DECISION NEEDED:" comments in the last 14d (1 still unanswered) from: writer-a`)
	assert.Equal(t, []any{"writer-a"}, row.Data["askers"])

	require.NoError(t, app.store.DeleteNode(t.Context(), kept, false, "writer-a"))
	row, out = legacyDoctorRows(t)
	assert.Nil(t, row, "no row when every legacy comment is on a deleted ticket: %s", out)
}

// TestDoctor_DecisionsLegacy_UnreadableHandEditedWindowWarns pins that a
// hand-edited decisions.legacy_window that cannot be read warns with the
// exact fix, as history.max_entries_per_task does, instead of silently
// reading as 14d. The row then appears even without legacy comments.
func TestDoctor_DecisionsLegacy_UnreadableHandEditedWindowWarns(t *testing.T) {
	for _, bad := range []string{"ten", "0d", "400d", "-1h"} {
		t.Run(bad, func(t *testing.T) {
			initTestApp(t)
			id := createShowNode(t, "d")
			path := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(path, []byte("decisions.legacy_window: "+bad+"\n"), 0o600))
			cs, err := service.NewConfigService(path)
			require.NoError(t, err)
			app.configSvc = cs

			row, out := legacyDoctorRows(t)
			require.NotNil(t, row, "an unreadable window shows the row even without legacy comments: %s", out)
			assert.Equal(t, "warn", row.Status)
			assert.Contains(t, row.Detail, `no addressed "DECISION NEEDED:" comments in the last 14d`)
			assert.Contains(t, row.Detail, `decisions.legacy_window is set to "`+bad+`", which is not a window above zero and at most 365d, so the default 14d applies`)
			assert.Equal(t, `mtix config set decisions.legacy_window <window> (such as 14d or 36h, at most 365d), or mtix config set decisions.legacy_window "" for the default 14d`, row.Fix)

			addLegacyComment(t, "c1", id, "writer-a", "owner", "DECISION NEEDED: x", time.Now().UTC().Add(-time.Hour))
			row, out = legacyDoctorRows(t)
			require.NotNil(t, row, out)
			assert.Equal(t, "warn", row.Status)
			assert.Contains(t, row.Detail, `1 addressed "DECISION NEEDED:" comments in the last 14d (1 still unanswered) from: writer-a; decisions.legacy_window is set to "`+bad+`"`)
		})
	}
}
