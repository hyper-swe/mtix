// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"

	"github.com/hyper-swe/mtix/internal/service"
)

// appendDecisionIndexCheck warns mtix sync doctor's reader that the decision
// index is behind and names the repair. It runs before the expiry of dead
// registrations, whose write may repair the index. A current index adds no row.
func appendDecisionIndexCheck(ctx context.Context, report DoctorReport) DoctorReport {
	if app.store == nil {
		return report
	}
	stale, err := app.store.DecisionIndexStale(ctx)
	switch {
	case err != nil:
		return appendDoctorCheck(report, DoctorCheck{Name: service.DecisionIndexID, Pass: true, Warn: true,
			Detail: "decision index not checked: " + err.Error()})
	case stale:
		return appendDoctorCheck(report, DoctorCheck{Name: service.DecisionIndexID, Pass: true, Warn: true,
			Detail: "the decision index is behind", Fix: "mtix decisions reindex"})
	}
	return report
}
