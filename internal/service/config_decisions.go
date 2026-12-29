// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/hyper-swe/mtix/internal/model"
)

// decisions.* settings (MTIX-219.15, ADR-008 sections 4.8, 5.5, 6.7, 9.4).
// All are local workspace config; none is part of synced state.
const (
	// DecisionsAnswerAsKey picks the author id this host writes answers as.
	DecisionsAnswerAsKey = "decisions.answer_as"
	// DecisionsAwaitingOutcomeDaysKey is the doctor decisions.awaiting-outcome age.
	DecisionsAwaitingOutcomeDaysKey = "decisions.awaiting_outcome_days"
	// DecisionsMaxRefusalsKey is the refusal count at which a card shows needs_user
	// (ADR-008 section 3.4; the flag is named needs_user since MTIX-219.8).
	DecisionsMaxRefusalsKey = "decisions.max_refusals"
	// DecisionsRaisePerHourKey caps raises per hour; unset means no cap.
	DecisionsRaisePerHourKey = "decisions.raise_per_hour"
	// DecisionsLegacyWindowKey is the legacy-section age out, in days.
	DecisionsLegacyWindowKey = "decisions.legacy_window"
	// DecisionsShowLegacyKey shows the legacy section.
	DecisionsShowLegacyKey = "decisions.show_legacy"
	// DecisionsRequireLinkPrefix prefixes the per-category required link kind.
	DecisionsRequireLinkPrefix = "decisions.require_link."
	// DecisionsRequireLinkPattern is how the per-category key is listed.
	DecisionsRequireLinkPattern = DecisionsRequireLinkPrefix + "<category>"

	// MaxDecisionsDays bounds a day-count setting so a typo cannot overflow a duration.
	MaxDecisionsDays = 3650
	// MaxDecisionsCount bounds the count settings.
	MaxDecisionsCount = 1000000
	// maxDecisionsCategoryLen bounds a category name.
	maxDecisionsCategoryLen = 64
)

// decisionsLinkKinds is the closed set of ADR-008 section 3 link kinds.
var decisionsLinkKinds = map[string]bool{
	"review": true, "pr": true, "ci": true, "doc": true, "ticket": true, "other": true,
}

// isDecisionsRequireLinkKey reports a well-formed decisions.require_link.<category> key.
func isDecisionsRequireLinkKey(key string) bool {
	category, ok := strings.CutPrefix(key, DecisionsRequireLinkPrefix)
	if !ok || category == "" || len(category) > maxDecisionsCategoryLen {
		return false
	}
	for _, c := range category {
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isDigit && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// decisionsPositive parses a positive whole number up to max; empty is allowed
// when allowEmpty (the setting is then unset).
func decisionsPositive(key, v string, maxValue int, allowEmpty bool) (int, error) {
	s := strings.TrimSpace(v)
	if s == "" && allowEmpty {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > maxValue {
		return 0, fmt.Errorf("%s must be a whole number from 1 to %d, not %q: %w",
			key, maxValue, v, model.ErrInvalidInput)
	}
	return n, nil
}

func validateDecisionsPositive(key string, maxValue int, allowEmpty bool) func(string) error {
	return func(v string) error {
		_, err := decisionsPositive(key, v, maxValue, allowEmpty)
		return err
	}
}

// canonicalDecisionsValue is the form a validated decisions.* value is stored
// in: a count or day setting as its plain whole number ("" stays unset), and
// show_legacy as lower-case true or false. Readers then never normalise it
// (MTIX-219.15; the keys are ADR-008 sections 3.4, 5.5, 6.7 and 10).
func canonicalDecisionsValue(key, v string) string {
	switch key {
	case DecisionsAwaitingOutcomeDaysKey, DecisionsMaxRefusalsKey, DecisionsRaisePerHourKey, DecisionsLegacyWindowKey:
		s := strings.TrimSpace(v)
		n, err := strconv.Atoi(s)
		if err != nil {
			return s // only "" reaches here: the validator refused every other non-number
		}
		return strconv.Itoa(n)
	case DecisionsShowLegacyKey:
		return strings.ToLower(strings.TrimSpace(v))
	}
	return v
}

func validateDecisionsAnswerAs(v string) error {
	if v == "" {
		return nil
	}
	if !model.IsValidAuthorID(v) || v == "cli" {
		return fmt.Errorf("%s must be a valid author id other than cli, not %q: %w",
			DecisionsAnswerAsKey, v, model.ErrInvalidInput)
	}
	return nil
}

func validateDecisionsShowLegacy(v string) error {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "false":
		return nil
	}
	return fmt.Errorf("%s must be true or false, not %q: %w", DecisionsShowLegacyKey, v, model.ErrInvalidInput)
}

// validateDecisionsRequireLink checks the value of a require_link key: one
// link kind, or empty to clear.
func validateDecisionsRequireLink(key, v string) error {
	if v == "" || decisionsLinkKinds[v] {
		return nil
	}
	return fmt.Errorf("%s must be one of review, pr, ci, doc, ticket, other, not %q: %w",
		key, v, model.ErrInvalidInput)
}

// DecisionsRequireLink returns the link kind a raise in category must carry, or "".
func (cs *ConfigService) DecisionsRequireLink(category string) string {
	return cs.values[DecisionsRequireLinkPrefix+category]
}
