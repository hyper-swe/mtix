// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

type legacyDoctorRow struct {
	ID, Status, Detail, Fix string
	Data                    map[string]any
}

func legacyDoctorRows(t *testing.T) (*legacyDoctorRow, string) {
	t.Helper()
	svc, err := newConfiguredDoctorService()
	require.NoError(t, err)
	var out bytes.Buffer
	require.NoError(t, runDoctor(t.Context(), &out, svc, doctorOutputOptions{JSON: true}))
	var rows []legacyDoctorRow
	require.NoError(t, json.Unmarshal(out.Bytes(), &rows), out.String())
	for i := range rows {
		if rows[i].ID == "decisions.legacy" {
			return &rows[i], out.String()
		}
	}
	return nil, out.String()
}

func addLegacyComment(t *testing.T, id, node, author, to, text string, at time.Time) {
	t.Helper()
	require.NoError(t, app.store.AppendAnnotation(t.Context(), node, model.Annotation{ID: id, Author: author, Addressee: to, Text: text, CreatedAt: at}))
	// The journal stamps the emit time; set the event's wall clock to at.
	res, err := app.store.WriteDB().ExecContext(t.Context(), `UPDATE sync_events SET wall_clock_ts = ? WHERE op_type = 'comment' AND json_extract(payload, '$.annotation.id') = ?`, at.UnixMilli(), id)
	require.NoError(t, err)
	n, err := res.RowsAffected()
	require.NoError(t, err)
	require.Equal(t, int64(1), n, "one comment event for %s", id)
}

// TestDoctor_DecisionsLegacy_NamesAskersStillUsingThePrefix pins the doctor
// decisions.legacy row (ADR-008 section 10): an info row naming the askers
// that used the legacy prefix inside decisions.legacy_window, with the open
// count, and no row on a board without legacy comments.
func TestDoctor_DecisionsLegacy_NamesAskersStillUsingThePrefix(t *testing.T) {
	initTestApp(t)
	id := createShowNode(t, "d")
	row, out := legacyDoctorRows(t)
	require.Nil(t, row, "no row without legacy comments: %s", out)

	now := time.Now().UTC()
	addLegacyComment(t, "c1", id, "writer-b", "owner", "DECISION NEEDED: one?", now.Add(-3*time.Hour))
	addLegacyComment(t, "c2", id, "writer-a", "owner", "  DECISION NEEDED: two?", now.Add(-2*time.Hour))
	addLegacyComment(t, "c3", id, "owner", "writer-a", "go ahead", now.Add(-time.Hour))
	addLegacyComment(t, "c4", id, "writer-c", "owner", "decision needed: not the prefix", now.Add(-time.Hour))
	addLegacyComment(t, "c5", id, "writer-d", "", "DECISION NEEDED: not addressed", now.Add(-time.Hour))
	addLegacyComment(t, "c6", id, "writer-e", "owner", "DECISION NEEDED: too old", now.Add(-15*24*time.Hour))

	row, out = legacyDoctorRows(t)
	require.NotNil(t, row, out)
	assert.Equal(t, "info", row.Status)
	assert.Empty(t, row.Fix)
	assert.Contains(t, row.Detail, `2 addressed "DECISION NEEDED:" comments in the last 14d (1 still unanswered) from: writer-a, writer-b`)
	assert.Equal(t, float64(2), row.Data["comments"])
	assert.Equal(t, float64(1), row.Data["open"])
	assert.Equal(t, []any{"writer-a", "writer-b"}, row.Data["askers"])
	assert.Equal(t, float64(14*24*3600), row.Data["window_seconds"])
}

// TestDoctor_DecisionsLegacy_FollowsTheConfiguredWindow pins that the row
// reads decisions.legacy_window, and caps the askers named in the text.
func TestDoctor_DecisionsLegacy_FollowsTheConfiguredWindow(t *testing.T) {
	initTestApp(t)
	id := createShowNode(t, "d")
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	prev := doctorNow
	doctorNow = func() time.Time { return now }
	t.Cleanup(func() { doctorNow = prev })
	for i, writer := range []string{"l01", "l02", "l03", "l04", "l05", "l06", "l07", "l08", "l09", "l10", "l11", "l12"} {
		addLegacyComment(t, "n"+writer, id, writer, "owner", "DECISION NEEDED: x", now.Add(-time.Duration(i+1)*time.Hour))
	}
	addLegacyComment(t, "old", id, "l99", "owner", "DECISION NEEDED: x", now.Add(-50*time.Hour))

	row, out := legacyDoctorRows(t)
	require.NotNil(t, row, out)
	assert.Contains(t, row.Detail, "13 addressed", "the 50h entry is inside the default 14d window")
	assert.Contains(t, row.Detail, "from: l01, l02, l03, l04, l05, l06, l07, l08, l09, l10 and 3 more")
	assert.Len(t, row.Data["askers"], 13)

	_, err := app.configSvc.Set("decisions.legacy_window", "36h")
	require.NoError(t, err)
	row, out = legacyDoctorRows(t)
	require.NotNil(t, row, out)
	assert.Contains(t, row.Detail, "12 addressed")
	assert.Contains(t, row.Detail, "in the last 36h0m0s")
	assert.NotContains(t, row.Detail, "l99")

	_, err = app.configSvc.Set("decisions.legacy_window", "5h")
	require.NoError(t, err)
	row, out = legacyDoctorRows(t)
	require.NotNil(t, row, out)
	assert.Contains(t, row.Detail, `4 addressed "DECISION NEEDED:" comments in the last 5h0m0s (4 still unanswered) from: l01, l02, l03, l04`,
		"the 5h entry is at the window edge and has left")

	_, err = app.configSvc.Set("decisions.legacy_window", "1h")
	require.NoError(t, err)
	row, out = legacyDoctorRows(t)
	require.Nil(t, row, "every entry is at or past the window: %s", out)
}
