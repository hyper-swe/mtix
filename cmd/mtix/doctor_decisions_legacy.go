// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// decisionsLegacyCheckID is the id of the legacy DECISION NEEDED: doctor row.
const decisionsLegacyCheckID = "decisions.legacy"

// decisionsLegacyAskersShown caps the askers named in the row's text; --json
// lists them all.
const decisionsLegacyAskersShown = 10

// doctorNow is the doctor's clock; tests replace it.
var doctorNow = time.Now

// decisionsLegacyWindowKey is the config key the row reads its window from.
const decisionsLegacyWindowKey = "decisions.legacy_window"

// legacyCommentsSince reads the addressed comments the row scans; tests
// replace it to make the read fail.
var legacyCommentsSince = func(ctx context.Context, since time.Time) ([]sqlite.AddressedComment, error) {
	return app.store.AddressedCommentsSince(ctx, since)
}

// registerDecisionsLegacyCheck adds the decisions.legacy row (ADR-008 section
// 10, MTIX-219.22): the askers that still raise decisions with the legacy
// "DECISION NEEDED:" prefix within decisions.legacy_window, and how many of
// those entries are still open. The row appears only when there is one, when
// the comments cannot be read, or when the window cannot be read. It is info:
// the structured decision commands are not released yet, so there is nothing
// to switch to. A read failure warns, and so does a hand-edited window that
// cannot be read (it is read as the default), with the exact fix.
func registerDecisionsLegacyCheck(svc *service.DoctorService) error {
	if app.store == nil || app.configSvc == nil {
		return nil
	}
	now := doctorNow().UTC()
	window := app.configSvc.DecisionsLegacyWindow()
	raw, unreadable := app.configSvc.DecisionsLegacyWindowUnreadable()
	rows, err := legacyCommentsSince(context.Background(), now.Add(-window))
	var row service.DoctorResult
	if err != nil {
		row = service.DoctorResult{Status: service.DoctorWarn, Detail: "could not read addressed comments: " + err.Error()}
	} else {
		var ok bool
		if row, ok = decisionsLegacyRow(rows, now, window); !ok {
			if !unreadable {
				return nil
			}
			row = service.DoctorResult{Status: service.DoctorInfo,
				Detail: fmt.Sprintf("no addressed %q comments in the last %s", service.LegacyDecisionPrefix, legacyWindowText(window))}
		}
	}
	if unreadable {
		// A hand-edited config.yaml bypasses the check mtix config set makes.
		row.Status = service.DoctorWarn
		row.Detail += fmt.Sprintf("; %s is set to %q, which is not a window above zero and at most 365d, so the default %s applies",
			decisionsLegacyWindowKey, raw, legacyWindowText(window))
		row.Fix = "mtix config set " + decisionsLegacyWindowKey + " <window> (such as 14d or 36h, at most 365d), or mtix config set " +
			decisionsLegacyWindowKey + ` "" for the default ` + legacyWindowText(window)
	}
	return svc.Register(service.DoctorCheck{ID: decisionsLegacyCheckID, Run: func(context.Context) service.DoctorResult { return row }})
}

func decisionsLegacyRow(rows []sqlite.AddressedComment, now time.Time, window time.Duration) (service.DoctorResult, bool) {
	comments := make([]service.LegacyComment, 0, len(rows))
	var askers []string
	legacy := 0
	for _, r := range rows {
		c := service.LegacyComment{EventID: r.EventID, Ticket: r.NodeID, Author: r.Author, To: r.To, Body: r.Body, At: r.At, HasDecision: r.HasDecision}
		comments = append(comments, c)
		if service.IsLegacyDecision(c) && now.Before(c.At.Add(window)) {
			legacy++
			if !slices.Contains(askers, c.Author) {
				askers = append(askers, c.Author)
			}
		}
	}
	if legacy == 0 {
		return service.DoctorResult{}, false
	}
	slices.Sort(askers)
	open := len(service.LegacyDecisions(comments, now, window))
	shown := askers
	if len(shown) > decisionsLegacyAskersShown {
		shown = shown[:decisionsLegacyAskersShown]
	}
	detail := fmt.Sprintf("%d addressed %q comments in the last %s (%d still unanswered) from: %s",
		legacy, service.LegacyDecisionPrefix, legacyWindowText(window), open, strings.Join(shown, ", "))
	if more := len(askers) - len(shown); more > 0 {
		detail += fmt.Sprintf(" and %d more", more)
	}
	return service.DoctorResult{Status: service.DoctorInfo, Detail: detail,
		Data: map[string]any{"comments": legacy, "open": open, "askers": askers, "window_seconds": int64(window / time.Second)}}, true
}

// legacyWindowText writes whole days as 14d and anything else as a duration.
func legacyWindowText(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	}
	return d.String()
}
