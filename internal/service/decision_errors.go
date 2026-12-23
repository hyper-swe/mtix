// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"errors"
	"fmt"

	"github.com/hyper-swe/mtix/internal/model"
)

// DecisionCode is a stable ADR-008 section 9.1 error code.
type DecisionCode string

// Service-owned section 9.1 codes. The adapter-owned codes are listed in
// DecisionAdapterErrors and are never produced here (lead ruling 2026-11-24).
const (
	DecisionNotFound          DecisionCode = "NOT_FOUND"
	DecisionAmbiguousID       DecisionCode = "AMBIGUOUS_ID"
	DecisionInvalidInput      DecisionCode = "INVALID_INPUT"
	DecisionInputRequired     DecisionCode = "INPUT_REQUIRED"
	DecisionNoteRequired      DecisionCode = "NOTE_REQUIRED"
	DecisionLinkRequired      DecisionCode = "LINK_REQUIRED"
	DecisionLinkNotOpened     DecisionCode = "LINK_NOT_OPENED"
	DecisionConflict          DecisionCode = "CONFLICT"
	DecisionConflictedCode    DecisionCode = "CONFLICTED"
	DecisionWithdrawnCode     DecisionCode = "WITHDRAWN"
	DecisionSupersededCode    DecisionCode = "SUPERSEDED"
	DecisionAppliedCode       DecisionCode = "APPLIED"
	DecisionTicketDeletedCode DecisionCode = "TICKET_DELETED"
	DecisionUnsupported       DecisionCode = "UNSUPPORTED_DECISION"
	DecisionSelfAnswer        DecisionCode = "FORBIDDEN_SELF_ANSWER"
	DecisionNotAnAnswerer     DecisionCode = "NOT_AN_ANSWERER"
	DecisionUserChannel       DecisionCode = "USER_CHANNEL_REQUIRED" // wire word user (DESK-1.393 A; founder ruling 2198 A)
	DecisionNotAsker          DecisionCode = "NOT_ASKER"
	DecisionIdentityRequired  DecisionCode = "IDENTITY_REQUIRED"
	DecisionAttestation       DecisionCode = "ATTESTATION_REQUIRED"
	DecisionRateLimited       DecisionCode = "RATE_LIMITED"
	DecisionBusy              DecisionCode = "BUSY" // a concurrent write moved the fence on every attempt (MTIX-219.46)
)

// DecisionAdapterErrors maps each section 9.1 code that an adapter owns to the
// ticket that implements it (MTIX-219.8 annotation, lead ruling 2026-11-24).
// RATE_LIMITED is service-owned (raise only, decisions.raise_per_hour).
var DecisionAdapterErrors = map[string]string{
	"NOT_LOOPBACK":             "MTIX-219.18",
	"ORIGIN_MISMATCH":          "MTIX-219.18",
	"SESSION_REQUIRED":         "MTIX-219.19",
	"TOKEN_INVALID":            "MTIX-219.19",
	"TOKEN_EXPIRED":            "MTIX-219.19",
	"FRONTEND_TOKEN_INVALID":   "MTIX-219.30",
	"NOT_ALLOWED_VIA_FRONTEND": "MTIX-219.30",
}

// ErrDecisionNotFound and ErrDecisionAmbiguous are the store port's lookup
// results; ErrDecisionTicketDeleted reports a raise on a deleted ticket.
var (
	ErrDecisionNotFound      = errors.New("decision not found")
	ErrDecisionAmbiguous     = errors.New("decision id is ambiguous")
	ErrDecisionTicketDeleted = errors.New("ticket is deleted")
	// ErrDecisionFenceMoved: a decision the write depends on changed after its
	// lookups (MTIX-219.46); the service redoes the lookups.
	ErrDecisionFenceMoved = errors.New("decision changed during the write")
)

// DecisionError carries a stable code, a message and the fix to print.
type DecisionError struct {
	Code DecisionCode
	Msg  string
	Fix  string
}

func (e *DecisionError) Error() string {
	if e.Fix != "" {
		return fmt.Sprintf("%s: %s (%s)", e.Code, e.Msg, e.Fix)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Msg)
}

// Unwrap lets callers match model.ErrInvalidInput for input faults.
func (e *DecisionError) Unwrap() error {
	switch e.Code {
	case DecisionInvalidInput, DecisionInputRequired, DecisionNoteRequired, DecisionLinkRequired, DecisionLinkNotOpened:
		return model.ErrInvalidInput
	case DecisionNotFound:
		return model.ErrNotFound
	default:
		return nil
	}
}

// DecisionErrorCode returns the section 9.1 code in err's chain, or "".
func DecisionErrorCode(err error) DecisionCode {
	var de *DecisionError
	if errors.As(err, &de) {
		return de.Code
	}
	return ""
}

func decisionFail(code DecisionCode, fix, format string, args ...any) error {
	return &DecisionError{Code: code, Msg: fmt.Sprintf(format, args...), Fix: fix}
}

// mapDecisionStoreErr turns the port's lookup sentinels into coded errors.
func mapDecisionStoreErr(err error, what string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrDecisionNotFound):
		return decisionFail(DecisionNotFound, "", "%s not found", what)
	case errors.Is(err, ErrDecisionAmbiguous):
		return ambiguousDecisionErr(err, what)
	case errors.Is(err, ErrDecisionFenceMoved):
		return err
	case errors.Is(err, ErrDecisionTicketDeleted):
		return decisionFail(DecisionTicketDeletedCode, "", "%s is on a deleted ticket", what)
	default:
		return fmt.Errorf("%s: %w", what, err)
	}
}
