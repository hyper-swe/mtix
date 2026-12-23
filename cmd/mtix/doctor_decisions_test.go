// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/postgres/transport"
)

type decisionDoctorJSONRow struct {
	ID, Status, Detail, Fix string
	Data                    map[string]any
}

func decisionDoctorJSON(t *testing.T) map[string]decisionDoctorJSONRow {
	t.Helper()
	svc, err := newConfiguredDoctorService()
	require.NoError(t, err)
	var out bytes.Buffer
	_ = runDoctor(t.Context(), &out, svc, doctorOutputOptions{JSON: true}) // a warn row may fail the run
	var rows []decisionDoctorJSONRow
	require.NoError(t, json.Unmarshal(out.Bytes(), &rows), out.String())
	byID := map[string]decisionDoctorJSONRow{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	return byID
}

func raiseCLIDecision(t *testing.T, ticket string) string {
	t.Helper()
	svc, err := service.NewDecisionService(service.NewSQLiteDecisionStore(app.store), service.DecisionConfig{Now: func() time.Time { return time.Now().UTC() }})
	require.NoError(t, err)
	res, err := svc.Raise(context.Background(), service.RaiseRequest{Author: "agent-a", TicketID: ticket, To: "founder", RequestKey: "k1",
		Request: model.DecisionRequest{Question: "Merge it?", Asker: model.DecisionActor{Kind: "agent"}, AnswerableBy: "user", RequiresOutcome: true,
			Options: []model.DecisionOption{{ID: "approve", Label: "approve"}}}})
	require.NoError(t, err)
	return res.EventID
}

// TestDoctor_DecisionChecks_DeletedTicketInJSON: MTIX-219.16 acceptance 2,
// the rows are machine-readable with --json.
func TestDoctor_DecisionChecks_DeletedTicketInJSON(t *testing.T) {
	initTestApp(t)
	ticket := createShowNode(t, "d")
	id := raiseCLIDecision(t, ticket)

	rows := decisionDoctorJSON(t)
	require.Equal(t, "pass", rows["decisions.deleted-ticket"].Status)
	require.Equal(t, "pass", rows["decisions.ticket-uncertain"].Status)

	require.NoError(t, app.store.DeleteNode(context.Background(), ticket, false, "admin"))
	rows = decisionDoctorJSON(t)
	row := rows["decisions.deleted-ticket"]
	require.Equal(t, "warn", row.Status)
	require.True(t, strings.HasPrefix(row.Fix, "Re-raise the decision on a live ticket"), row.Fix)
	cards, ok := row.Data["decisions"].([]any)
	require.True(t, ok, row.Data)
	require.Len(t, cards, 1)
	card := cards[0].(map[string]any)
	require.Equal(t, id, card["id"])
	require.Equal(t, ticket, card["ticket"])
	require.Equal(t, "invalid", card["state"])
	require.Equal(t, "pass", rows["decisions.ticket-uncertain"].Status)
}

func TestDoctor_DecisionChecks_AbsentWithoutDecisions(t *testing.T) {
	initTestApp(t)
	createShowNode(t, "d")
	rows := decisionDoctorJSON(t)
	require.NotContains(t, rows, "decisions.deleted-ticket")
	require.NotContains(t, rows, "decisions.ticket-uncertain")
}

// TestDoctor_DecisionChecks_FoldWhenTheRowRuns: the rows fold the decisions
// when doctor runs them, not when the check is registered (prereview S3).
func TestDoctor_DecisionChecks_FoldWhenTheRowRuns(t *testing.T) {
	initTestApp(t)
	ticket := createShowNode(t, "d")
	id := raiseCLIDecision(t, ticket)
	svc, err := newConfiguredDoctorService()
	require.NoError(t, err)

	require.NoError(t, app.store.DeleteNode(context.Background(), ticket, false, "admin"))
	var out bytes.Buffer
	_ = runDoctor(t.Context(), &out, svc, doctorOutputOptions{JSON: true})
	var rows []decisionDoctorJSONRow
	require.NoError(t, json.Unmarshal(out.Bytes(), &rows), out.String())
	for _, r := range rows {
		if r.ID == service.DecisionDoctorDeletedTicketID {
			require.Equal(t, "warn", r.Status, "the delete after registration is seen")
			require.Contains(t, r.Detail, service.DecisionShortID(id))
			return
		}
	}
	t.Fatalf("no %s row: %s", service.DecisionDoctorDeletedTicketID, out.String())
}

// listFailingDecisionStore fails the decision list; doctor reads nothing else
// before it.
type listFailingDecisionStore struct{ service.DecisionStore }

func (listFailingDecisionStore) ListDecisionIDs(context.Context, service.DecisionFilter) ([]string, error) {
	return nil, errors.New("disk I/O error")
}

// TestDoctor_DecisionChecks_ErrorsAreAFailRowUnderEachID: a setup error and a
// read error each give a fail row under both ids, so a consumer keyed on
// either id still finds it (prereview S3).
func TestDoctor_DecisionChecks_ErrorsAreAFailRowUnderEachID(t *testing.T) {
	failing, err := service.NewDecisionService(listFailingDecisionStore{}, service.DecisionConfig{Now: func() time.Time { return time.Now().UTC() }})
	require.NoError(t, err)
	for name, rows := range map[string]func(context.Context, string) service.DoctorResult{
		"setup error": decisionDoctorRows(nil, errors.New("decisions could not be read: no clock")),
		"read error":  decisionDoctorRows(failing, nil),
	} {
		for _, id := range decisionDoctorIDs {
			row := rows(t.Context(), id)
			require.Equal(t, id, row.ID, name)
			require.Equal(t, service.DoctorFail, row.Status, name)
			require.Contains(t, row.Detail, "decisions could not be read", name)
			require.NotEmpty(t, row.Fix, name)
		}
	}
}

// TestDoctor_DecisionChecks_RegistrationReadErrorIsAFailRowUnderEachID drives
// the registration path end to end: the board cannot be read when doctor
// checks for decisions, and doctor still reports a fail row under both ids
// instead of dropping the checks (prereview r2 optional S3).
func TestDoctor_DecisionChecks_RegistrationReadErrorIsAFailRowUnderEachID(t *testing.T) {
	svc := service.NewDoctorService(service.DoctorOptions{})
	require.NoError(t, registerDecisionDoctorChecksOn(svc, listFailingDecisionStore{}))
	rows, err := svc.Run(t.Context(), service.DoctorRunOptions{})
	require.ErrorIs(t, err, service.ErrDoctorChecksFailed)
	byID := map[string]service.DoctorResult{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	for _, id := range decisionDoctorIDs {
		row, ok := byID[id]
		require.True(t, ok, "no %s row: %v", id, rows)
		require.Equal(t, service.DoctorFail, row.Status, id)
		require.Contains(t, row.Detail, "decisions could not be read", id)
		require.Contains(t, row.Detail, "disk I/O error", id)
	}
}
func TestDecisionSharing_ProbeAndRelay_SeparateUnknownFromTracked(t *testing.T) {
	t.Setenv(transport.EnvDSN, "")
	initTestApp(t)
	dir := t.TempDir()
	prior := app.mtixDir
	app.mtixDir = dir
	t.Cleanup(func() { app.mtixDir = prior })
	probe := func(want, unknown bool) {
		t.Helper()
		a, b := tasksFileCommitted(t.Context())
		require.Equal(t, want, a)
		require.Equal(t, unknown, b)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	probe(false, true)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	git("init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tasks.json"), []byte("{}"), 0600))
	probe(false, false)
	git("add", "-f", "tasks.json")
	probe(true, false)
	svc, err := service.NewDecisionService(service.NewSQLiteDecisionStore(app.store), service.DecisionConfig{Now: time.Now})
	require.NoError(t, err)
	row := func() service.DoctorResult {
		return decisionDoctorRows(svc, nil)(t.Context(), "decisions.journal-only")
	}
	tracked := row()
	require.Equal(t, service.DoctorInfo, tracked.Status)
	require.Contains(t, tracked.Detail, "shared through tasks.json")
	_, err = app.configSvc.Set("sync.relay.dir", t.TempDir())
	require.NoError(t, err)
	require.Equal(t, service.DoctorPass, row().Status)
}
