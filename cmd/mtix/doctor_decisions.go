// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"os/exec"
	"sync"
	"time"

	"github.com/hyper-swe/mtix/internal/service"
)

// decisionDoctorIDs are the decision rows, in report order.
var decisionDoctorIDs = service.DecisionDoctorIDs()

// registerDecisionDoctorChecks adds read-only checks. A
// board without decisions gets no rows, so its report is unchanged. The
// decisions are folded when a row runs, once for all rows. An error setting
// up or reading the decisions becomes a fail row under each id rather than
// hiding the checks or stopping doctor.
func registerDecisionDoctorChecks(svc *service.DoctorService) error {
	if app.store == nil {
		return nil
	}
	return registerDecisionDoctorChecksOn(svc, service.NewSQLiteDecisionStore(app.store))
}

// registerDecisionDoctorChecksOn registers the decision rows over store.
func registerDecisionDoctorChecksOn(svc *service.DoctorService, store service.DecisionStore) error {
	ids := decisionDoctorIDs
	decisions, err := service.NewDecisionService(store, service.DecisionConfig{RequiredLinkKind: app.configSvc.DecisionLinkKind, MaxRefusals: app.configSvc.DecisionMaxRefusals, AwaitingOutcomeDays: app.configSvc.DecisionAwaitingDays, Now: func() time.Time { return time.Now().UTC() }})
	if err == nil {
		var has bool
		has, err = decisions.HasDecisions(context.Background())
		if err == nil && !has {
			var stale bool
			stale, err = decisions.DecisionIndexStale(context.Background())
			if err == nil && !stale {
				return nil
			}
			if stale {
				ids = []string{service.DecisionIndexID}
			}
		}
	}
	if err != nil {
		err = fmt.Errorf("decisions could not be read: %w", err)
	}
	rows := decisionDoctorRows(decisions, err)
	for _, id := range ids {
		if err := svc.Register(service.DoctorCheck{ID: id, Run: func(ctx context.Context) service.DoctorResult { return rows(ctx, id) }}); err != nil {
			return err
		}
	}
	return nil
}

// decisionDoctorRows returns the row of each id. The first row asked for
// folds the decisions; a setup error, or an error from the fold, is a fail
// row except where an index mismatch already explains the failure.
func decisionDoctorRows(decisions *service.DecisionService, setupErr error) func(context.Context, string) service.DoctorResult {
	var (
		once sync.Once
		rows []service.DoctorResult
		err  = setupErr
	)
	return func(ctx context.Context, id string) service.DoctorResult {
		once.Do(func() {
			if err == nil {
				req := configuredDoctorCollection()
				var shared, unknown bool
				if !req.Postgres && !req.Relay {
					shared, unknown = tasksFileCommitted(ctx)
				}
				if rows, err = decisions.DecisionHealth(ctx, app.authorID, shared, unknown); err != nil {
					err = fmt.Errorf("decisions could not be read: %w", err)
				}
			}
		})
		failed := err
		for _, row := range rows {
			if row.ID == id {
				return row
			}
		}
		if failed == nil {
			failed = fmt.Errorf("decisions doctor gave no %s row", id)
		}
		return service.DoctorResult{ID: id, Status: service.DoctorFail, Detail: failed.Error(),
			Fix: "run mtix doctor again; if the error stays, report it with the output of mtix doctor --json"}
	}
}

// tasksFileCommitted distinguishes an untracked file from an unavailable probe.
func tasksFileCommitted(ctx context.Context) (tracked, unknown bool) {
	if app.mtixDir == "" {
		return false, true
	}
	cmd := exec.CommandContext(ctx, "git", "ls-files", "--", "tasks.json")
	cmd.Dir = app.mtixDir
	out, err := cmd.Output()
	return err == nil && len(out) > 0, err != nil
}
