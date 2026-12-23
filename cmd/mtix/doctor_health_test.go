// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/service"
)

func TestDoctorDecisionsHealth(t *testing.T) {
	initTestApp(t)
	app.authorID = "reader"
	ticket := createShowNode(t, "decision")
	before := decisionDoctorJSON(t)
	for _, id := range decisionDoctorIDs {
		require.NotContains(t, before, id)
	}
	raiseCLIDecision(t, ticket)
	rows := decisionDoctorJSON(t)
	require.NotContains(t, rows, "decisions.legacy")
	for _, name := range strings.Fields("identity index invalid conflicted closed-unacked ticket-uncertain deleted-ticket awaiting-outcome overdue") {
		id := "decisions." + name
		require.Equal(t, "pass", rows[id].Status, id)
	}
	require.Equal(t, "pass", rows["decisions.link-policy"].Status, "the CLI passes the link requirements")
	require.Contains(t, []string{"info", "pass"}, rows["decisions.journal-only"].Status)
	for _, who := range []string{"", "cli"} {
		app.authorID = who
		r := decisionDoctorJSON(t)["decisions.identity"]
		require.Equal(t, "warn", r.Status)
		require.Equal(t, "mtix config set author_id <your-id>", r.Fix)
	}
}

func TestDoctorDecisionsIndexReadOnly(t *testing.T) {
	initTestApp(t)
	raiseCLIDecision(t, createShowNode(t, "decision"))
	db := app.store.WriteDB()
	for _, stmt := range []string{
		"UPDATE decision_index_meta SET projector_version=1",

		"DELETE FROM decision_index_meta",
		"DELETE FROM decision_index",
	} {
		_, err := db.ExecContext(t.Context(), stmt)
		require.NoError(t, err)
		row := decisionDoctorJSON(t)["decisions.index"]
		require.Equal(t, "warn", row.Status, stmt)
		require.Equal(t, "mtix decisions reindex", row.Fix)
	}
	var n int
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT count(*) FROM decision_index_meta").Scan(&n))
	require.Zero(t, n)
}

func TestDoctorDecisionsOutput(t *testing.T) {
	raw := "bad\n\x1b[31m\u202eid"
	rows := []service.DoctorResult{{ID: "decisions.invalid", Status: service.DoctorWarn, Detail: raw, Data: map[string]any{"ids": []string{raw}}}}
	var out bytes.Buffer
	require.NoError(t, writeDoctorRows(&out, rows, false))
	require.Equal(t, "[WARN] decisions.invalid "+format.SafeLine(raw)+"\n", out.String())
	out.Reset()
	require.NoError(t, writeDoctorRows(&out, rows, true))
	var decoded []decisionDoctorJSONRow
	require.NoError(t, json.Unmarshal(out.Bytes(), &decoded))
	require.Equal(t, raw, decoded[0].Detail)
	require.Equal(t, []any{raw}, decoded[0].Data["ids"])
}

func TestDoctorDecisionsFixCommands(t *testing.T) {
	for _, args := range []string{"config set author_id reader", "decisions reindex", "decisions list --all --closed-unacked --json", "decisions list --state open --json", "decisions show d-01234567", "decisions list", "decisions set-aside d-01234567", "doctor --json"} {
		require.NoError(t, validateDecisionExample(strings.Fields(args)), args)
	}
}
