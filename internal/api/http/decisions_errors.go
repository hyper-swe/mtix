// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/service"
)

// Adapter-owned ADR-008 section 9.1 codes (service.DecisionAdapterErrors).
const (
	codeNotLoopback         = "NOT_LOOPBACK"
	codeOriginMismatch      = "ORIGIN_MISMATCH"
	codeSessionRequired     = "SESSION_REQUIRED"
	codeNotAllowedViaFront  = "NOT_ALLOWED_VIA_FRONTEND"
	codeDecisionsOff        = "DECISIONS_UNAVAILABLE"
	codeInvalidDecisionBody = "INVALID_INPUT"
)

// codeDecisionBusy is the service code for a write that lost to concurrent
// writes on every attempt (MTIX-219.46). It is spelled out here so that the
// mapping does not depend on which change lands first. The caller may retry.
const codeDecisionBusy service.DecisionCode = "BUSY"

// decisionBusyRetryAfter is the Retry-After of codeDecisionBusy, in seconds.
const decisionBusyRetryAfter = "1"

// DecisionAPIError is an adapter-level refusal with a stable code.
type DecisionAPIError struct {
	Status int
	Code   string
	Msg    string
	Fix    string
}

func (e *DecisionAPIError) Error() string { return e.Code + ": " + e.Msg }

// decisionErrorBody is the ErrorResponse shape plus the optional fix text.
type decisionErrorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Fix     string `json:"fix,omitempty"`
	} `json:"error"`
}

// decisionStatus maps each service-owned ADR-008 code to an HTTP status.
var decisionStatus = map[service.DecisionCode]int{
	service.DecisionNotFound:          http.StatusNotFound,
	service.DecisionAmbiguousID:       http.StatusConflict,
	service.DecisionInvalidInput:      http.StatusBadRequest,
	service.DecisionInputRequired:     http.StatusBadRequest,
	service.DecisionNoteRequired:      http.StatusBadRequest,
	service.DecisionLinkRequired:      http.StatusBadRequest,
	service.DecisionLinkNotOpened:     http.StatusBadRequest,
	service.DecisionConflict:          http.StatusConflict,
	service.DecisionConflictedCode:    http.StatusConflict,
	service.DecisionWithdrawnCode:     http.StatusConflict,
	service.DecisionSupersededCode:    http.StatusConflict,
	service.DecisionAppliedCode:       http.StatusConflict,
	service.DecisionTicketDeletedCode: http.StatusConflict,
	service.DecisionUnsupported:       http.StatusUnprocessableEntity,
	service.DecisionSelfAnswer:        http.StatusForbidden,
	service.DecisionNotAnAnswerer:     http.StatusForbidden,
	service.DecisionUserChannel:       http.StatusForbidden,
	service.DecisionNotAsker:          http.StatusForbidden,
	service.DecisionIdentityRequired:  http.StatusForbidden,
	service.DecisionAttestation:       http.StatusForbidden,
	service.DecisionRateLimited:       http.StatusTooManyRequests,
	codeDecisionBusy:                  http.StatusServiceUnavailable,
}

func writeDecisionError(c *gin.Context, status int, code, msg, fix string) {
	var b decisionErrorBody
	b.Error.Code = code
	b.Error.Message = format.SafeText(msg)
	b.Error.Fix = format.SafeText(fix)
	c.AbortWithStatusJSON(status, b)
}

// handleDecisionError answers an error from the service or the adapter. A
// coded service error keeps its code and fix; a code without a mapping is a
// server fault (500), never the caller's. Anything else falls back to the
// shared HandleError mapping (no internal detail leaks).
func handleDecisionError(c *gin.Context, err error) {
	var ae *DecisionAPIError
	if errors.As(err, &ae) {
		writeDecisionError(c, ae.Status, ae.Code, ae.Msg, ae.Fix)
		return
	}
	var de *service.DecisionError
	if errors.As(err, &de) {
		status, ok := decisionStatus[de.Code]
		if !ok {
			status = http.StatusInternalServerError
		}
		if de.Code == codeDecisionBusy {
			c.Header("Retry-After", decisionBusyRetryAfter)
		}
		writeDecisionError(c, status, string(de.Code), de.Msg, de.Fix)
		return
	}
	HandleError(c, err)
	c.Abort()
}

func decisionBadBody(msg string) error {
	return &DecisionAPIError{Status: http.StatusBadRequest, Code: codeInvalidDecisionBody, Msg: msg}
}
