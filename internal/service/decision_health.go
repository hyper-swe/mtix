// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

type decisionSurvey struct {
	requiredKind   func(string) string
	viewer         string
	now            time.Time
	views          []DecisionView
	indexStale     bool
	unknownSharing bool
	shared         bool // tasks.json is committed and there is no hub or relay
	requireLink    func(category string) bool
}

// DecisionDoctorIDs returns the registered checks in display order.
func DecisionDoctorIDs() []string {
	ids := []string{DecisionDoctorDeletedTicketID, DecisionDoctorTicketUncertainID}
	for _, check := range decisionHealthChecks {
		ids = append(ids, check.id)
	}
	return ids
}

// DecisionIndexID names the projection check.
const DecisionIndexID = "decisions.index"

// decisionHealthChecks are the rows, in the order of ADR-008 section 8.3.
var decisionHealthChecks = []struct {
	id  string
	row func(decisionSurvey) DoctorResult
}{
	{"decisions.identity", decisionIdentityRow},
	{DecisionIndexID, decisionIndexRow},
	{"decisions.invalid", decisionInvalidRow},
	{"decisions.conflicted", decisionConflictedRow},
	{"decisions.closed-unacked", decisionClosedUnackedRow},
	{"decisions.journal-only", decisionJournalOnlyRow},
	{"decisions.link-policy", decisionLinkPolicyRow},
	{"decisions.awaiting-outcome", decisionAwaitingOutcomeRow},
	{"decisions.overdue", decisionOverdueRow},
}

// DecisionHealth includes the two ticket checks and folds each card once.
func (s *DecisionService) DecisionHealth(ctx context.Context, viewer string, shared, unknownSharing bool) ([]DoctorResult, error) {
	survey := decisionSurvey{viewer: viewer, shared: shared, unknownSharing: unknownSharing, now: s.cfg.Now(), requiredKind: s.cfg.RequiredLinkKind, requireLink: s.cfg.RequireLink}
	if requireDecisionIdentity(viewer) != nil {
		survey.viewer = ""
	}
	stale, err := s.DecisionIndexStale(ctx)
	if err != nil {
		return nil, err
	}
	survey.indexStale = stale
	rows, err := s.doctorTickets(ctx, func(l loaded) {
		v := s.view(l, survey.viewer)
		if v.Flags == nil {
			v.Flags = &DecisionFlags{AwaitingOutcomeStale: s.awaitingStale(l)}
		}
		survey.views = append(survey.views, v)
	})
	// A missing journal event may itself prevent the fold. Keep the
	// rebuild advice in that case; never report partial card findings.
	if err != nil && !stale {
		return nil, err
	}
	for _, check := range decisionHealthChecks {
		if err != nil && check.id != DecisionIndexID {
			continue
		}
		row := check.row(survey)
		row.ID = check.id
		rows = append(rows, row)
	}
	return rows, err
}

// DecisionIndexStale checks for a pending rebuild even on an empty projection.
func (s *DecisionService) DecisionIndexStale(ctx context.Context) (bool, error) {
	if probe, ok := s.store.(interface {
		DecisionIndexStale(context.Context) (bool, error)
	}); ok {
		return probe.DecisionIndexStale(ctx)
	}
	return false, nil
}

// matching returns the ids of the cards keep accepts, sorted.
func (s decisionSurvey) matching(keep func(DecisionView) bool) []string {
	var ids []string
	for _, v := range s.views {
		if keep(v) {
			ids = append(ids, v.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

// decisionIDsRow passes with no ids, and otherwise names them with the fix.
func decisionIDsRow(ids []string, status DoctorStatus, pass, found, fix string) DoctorResult {
	if len(ids) == 0 {
		return DoctorResult{Status: DoctorPass, Detail: pass}
	}
	return DoctorResult{Status: status, Fix: fix, Data: map[string]any{"ids": ids},
		Detail: fmt.Sprintf("%d %s: %s", len(ids), found, strings.Join(ids, ", "))}
}

func decisionIdentityRow(s decisionSurvey) DoctorResult {
	if requireDecisionIdentity(s.viewer) != nil {
		return DoctorResult{Status: DoctorWarn, Fix: "mtix config set author_id <your-id>",
			Detail: "author_id is unset or cli, so raising and answering decisions are refused"}
	}
	return DoctorResult{Status: DoctorPass, Detail: "you write decisions as " + s.viewer}
}

func decisionInvalidRow(s decisionSurvey) DoctorResult {
	ids := s.matching(func(v DecisionView) bool {
		reason := v.Card.InvalidReason
		return reason == "malformed" || reason == "unsupported" || v.Card.UnsupportedEvents ||
			slices.ContainsFunc(v.Events, func(e DecisionFoldEvent) bool { return e.DecodeErr != nil })
	})
	return decisionIDsRow(ids, DoctorWarn, "every decision event is understood",
		"decisions hold malformed or unsupported events", "upgrade mtix here or on the sender of the listed decisions")
}

func decisionIndexRow(s decisionSurvey) DoctorResult {
	if s.indexStale {
		return DoctorResult{Status: DoctorWarn, Fix: "mtix decisions reindex",
			Detail: "the decision index does not match the journal and has not been rebuilt"}
	}
	return DoctorResult{Status: DoctorPass, Detail: "no decision index rebuild is pending"}
}

func decisionClosedUnackedRow(s decisionSurvey) DoctorResult {
	ids := s.matching(func(v DecisionView) bool { return v.Flags != nil && v.Flags.ClosedWithoutYourAnswer })
	return decisionIDsRow(ids, DoctorWarn, "no decision for you closed without your answer",
		"decisions closed without your answer", "mtix decisions list --all --closed-unacked --json")
}

func decisionJournalOnlyRow(s decisionSurvey) DoctorResult {
	if s.unknownSharing {
		return DoctorResult{Status: DoctorInfo, Detail: "tasks.json tracking could not be checked", Fix: "check whether Git tracks tasks.json before relying on file sharing"}
	}
	if s.shared {
		return DoctorResult{Status: DoctorInfo, Fix: "use a hub or a relay to share decisions",
			Detail: "the board is shared through tasks.json with no hub or relay, and decisions do not travel in tasks.json"}
	}
	return DoctorResult{Status: DoctorPass, Detail: "decisions are not left behind by the way this board is shared"}
}

func decisionLinkPolicyRow(s decisionSurvey) DoctorResult {
	if s.requireLink == nil && s.requiredKind == nil {
		return DoctorResult{Status: DoctorInfo, Detail: "link policy not evaluated: category requirements are unavailable", Fix: "review links on open decisions manually"}
	}
	ids := s.matching(func(v DecisionView) bool {
		return v.Card.State == DecisionOpen && v.Request != nil && v.Request.Category != "" &&
			MissingDecisionLink(v.Request, s.requiredKind, s.requireLink) != ""
	})
	return decisionIDsRow(ids, DoctorWarn, "every open decision has the links its category requires",
		"open decisions lack a link their category requires", "ask the asker to withdraw each one and raise it again with a link")
}

func decisionConflictedRow(s decisionSurvey) DoctorResult {
	ids := s.matching(func(v DecisionView) bool {
		return v.Card.State == DecisionConflicted || v.Card.OutcomeConflict
	})
	return decisionIDsRow(ids, DoctorWarn, "no conflicting answers or outcomes",
		"decisions have conflicting answers or outcomes", "mtix decisions show <id>")
}

func decisionAwaitingOutcomeRow(s decisionSurvey) DoctorResult {
	var askers []string
	ids := s.matching(func(v DecisionView) bool {
		stale := v.Flags != nil && v.Flags.AwaitingOutcomeStale && v.Card.PinnedAnswerID == ""
		if stale {
			askers = append(askers, v.Asker)
		}
		return stale
	})
	slices.Sort(askers)
	return decisionIDsRow(ids, DoctorWarn, "no answered decision is waiting too long for its outcome",
		"answered decisions have no outcome yet (asked by "+strings.Join(slices.Compact(askers), ", ")+")",
		"ask the asker to record the outcome for the effective answer")
}

func decisionOverdueRow(s decisionSurvey) DoctorResult {
	ids := s.matching(func(v DecisionView) bool {
		if s.viewer == "" || v.Card.State != DecisionOpen || v.To != s.viewer || v.Request == nil {
			return false
		}
		deadline, err := time.Parse(time.RFC3339, v.Request.Deadline)
		return err == nil && deadline.Before(s.now)
	})
	return decisionIDsRow(ids, DoctorInfo, "none of your open decisions is past its deadline",
		"of your open decisions are past their deadline", "mtix decisions list --state open --json")
}
