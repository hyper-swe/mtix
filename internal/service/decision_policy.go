// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"fmt"
	"github.com/hyper-swe/mtix/internal/model"
	"regexp"
	"strconv"
	"strings"
)

const linkPolicyPrefix = "decisions.require_link."

var policyWord = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

func linkPolicyKey(key string) bool {
	return strings.HasPrefix(key, linkPolicyPrefix) && policyWord.MatchString(strings.TrimPrefix(key, linkPolicyPrefix))
}
func validateDecisionPolicy(key, value string) error {
	if value == "" {
		return nil
	}
	if linkPolicyKey(key) && !policyWord.MatchString(value) {
		return fmt.Errorf("expected a link kind: %w", model.ErrInvalidInput)
	}
	if key == "decisions.max_refusals" || key == "decisions.awaiting_outcome_days" {
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || key == "decisions.awaiting_outcome_days" && n > 106751 {
			return fmt.Errorf("expected a valid positive decision limit: %w", model.ErrInvalidInput)
		}
	}
	return nil
}

// DecisionLinkKind reads the required kind for a category, or empty if unset.
func (cs *ConfigService) DecisionLinkKind(category string) string {
	if cs == nil || category == "" {
		return ""
	}
	return cs.values[linkPolicyPrefix+category]
}

// DecisionMaxRefusals is zero when escalation is not configured.
func (cs *ConfigService) DecisionMaxRefusals() int {
	if cs == nil {
		return 0
	}
	n, err := strconv.Atoi(cs.values["decisions.max_refusals"])
	if err != nil || n < 1 {
		return 0
	}
	return n
}

// MissingDecisionLink returns the missing kind, or "link" for an
// untyped requirement. An explicit kind takes precedence.
func MissingDecisionLink(req *model.DecisionRequest, kind func(string) string, anyLink func(string) bool) string {
	if req == nil || req.Category == "" {
		return ""
	}
	if kind != nil {
		if want := kind(req.Category); want != "" {
			for _, l := range req.Links {
				if l.Kind == want {
					return ""
				}
			}
			return want
		}
	}
	if len(req.Links) == 0 && anyLink != nil && anyLink(req.Category) {
		return "link"
	}
	return ""
}

// DecisionAwaitingDays is the local threshold for overdue outcomes.
func (cs *ConfigService) DecisionAwaitingDays() int {
	if cs != nil {
		n, err := strconv.Atoi(cs.values["decisions.awaiting_outcome_days"])
		if err == nil && n > 0 && n <= 106751 {
			return n
		}
	}
	return 3
}
