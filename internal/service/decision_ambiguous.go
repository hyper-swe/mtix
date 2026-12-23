// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"errors"
	"strings"
)

// AmbiguousDecisionError is ErrDecisionAmbiguous plus candidate ids (full when short ids collide) matching
// the reference, so the caller can list the candidates (ADR-008 section 2.1).
type AmbiguousDecisionError struct{ ShortIDs []string }

func (e *AmbiguousDecisionError) Error() string {
	return ErrDecisionAmbiguous.Error() + ": " + strings.Join(e.ShortIDs, ", ")
}

// Is makes errors.Is(err, ErrDecisionAmbiguous) true.
func (e *AmbiguousDecisionError) Is(target error) bool { return target == ErrDecisionAmbiguous }

// ambiguousDecisionErr is the AMBIGUOUS_ID error; it lists candidates when the
// store gave them.
func ambiguousDecisionErr(err error, what string) error {
	var amb *AmbiguousDecisionError
	if errors.As(err, &amb) && len(amb.ShortIDs) > 0 {
		return decisionFail(DecisionAmbiguousID, "use a longer id", "%s id is ambiguous; candidates: %s", what, strings.Join(amb.ShortIDs, ", "))
	}
	return decisionFail(DecisionAmbiguousID, "use a longer id", "%s id is ambiguous", what)
}
