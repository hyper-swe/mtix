// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/hyper-swe/mtix/internal/service"
)

// DecisionReader is the read half of the decisions service boundary: list and
// show. A server that holds only a reader cannot change a decision.
type DecisionReader interface {
	Show(ctx context.Context, ref, viewer string) (service.DecisionView, error)
	List(ctx context.Context, viewer string, f service.DecisionFilter) (service.DecisionPage, error)
}

// DecisionWriter is the change half: the asker's verbs, the answer and the
// three local acknowledgements.
type DecisionWriter interface {
	Raise(context.Context, service.RaiseRequest) (service.DecisionResult, error)
	Answer(context.Context, service.AnswerRequest) (service.DecisionResult, error)
	Outcome(context.Context, service.OutcomeRequest) (service.DecisionResult, error)
	Withdraw(context.Context, service.WithdrawRequest) (service.DecisionResult, error)
	AckClosed(ctx context.Context, ref, viewer string) error
	AckAttention(ctx context.Context, ref, viewer string) error
	SetAside(ctx context.Context, ref, viewer string) error
}

// DecisionAPI is the whole service boundary of the decisions REST surface
// (ADR-008 section 9.2). Every handler goes through it and holds no decision
// rule (Commandment 7). *service.DecisionService satisfies it.
type DecisionAPI interface {
	DecisionReader
	DecisionWriter
}

// Decision principal routes: how the caller proved who it is.
const (
	DecisionRouteCookie   = "cookie"   // web answer session (MTIX-219.19)
	DecisionRouteFrontend = "frontend" // consumer front-end token (MTIX-219.30)
)

// DecisionPrincipal is the bound identity of a request (ADR-008 section 6.2).
type DecisionPrincipal struct {
	ID      string // the bound id: the session's id or the front end's --as id
	Kind    string // user or agent
	Channel string // web, or frontend:<name>
	Route   string // DecisionRouteCookie or DecisionRouteFrontend
	// FrontendOrigin is the front end's registered --origin, or "" when it was
	// registered without one (section 6.3).
	FrontendOrigin string
}

// DecisionAuthenticator resolves the principal of a decisions request. It
// returns (nil, nil) when the request carries no credential, and a
// *DecisionAPIError (SESSION_REQUIRED, TOKEN_*, FRONTEND_TOKEN_INVALID) when a
// credential is present but wrong. Sessions and tokens belong to MTIX-219.19
// and MTIX-219.30; this ticket owns only the seam.
type DecisionAuthenticator interface {
	Authenticate(c *gin.Context) (*DecisionPrincipal, error)
}

// LegacyDecision is a read-only comment, not a card that accepts answers.
type LegacyDecision struct {
	EventID   string    `json:"event_id,omitempty"`
	To        string    `json:"to,omitempty"`
	NodeID    string    `json:"node_id"`
	Author    string    `json:"author"`
	At        time.Time `json:"at"`
	Text      string    `json:"text"`
	ReplyHint string    `json:"reply_hint"`
}

// DecisionRESTConfig carries the read-side facts the service view lacks.
// Every field is optional.
type DecisionRESTConfig struct {
	Auth DecisionAuthenticator
	// SyncedAt is the last completed hub or relay catch-up; nil omits it.
	SyncedAt func(context.Context) *time.Time
	// Legacy lists legacy decision comments for the list envelope.
	Legacy     func(context.Context) []LegacyDecision
	ReadLegacy func(context.Context, string) ([]LegacyDecision, error)
	// RequireLink is the decisions.require_link.<category> policy.
	RequiredLinkKind func(string) string
	RequireLink      func(category string) bool
}

// SetDecisionReader wires list and show only: every change route answers 503
// DECISIONS_UNAVAILABLE. Call it before serving. Without it and without
// SetDecisionAPI every decisions route answers 503.
func (s *Server) SetDecisionReader(api DecisionReader, cfg DecisionRESTConfig) {
	s.decisionReads, s.decisionWrites = api, nil
	s.decisionCfg = cfg
}

// SetDecisionAPI wires every decisions route, changes included. The asker
// routes take a local caller's X-Agent-ID as the author when cfg.Auth names no
// principal, so a server must not call this before it can authenticate
// (MTIX-219.19). Call it before serving.
func (s *Server) SetDecisionAPI(api DecisionAPI, cfg DecisionRESTConfig) {
	s.decisionReads, s.decisionWrites = api, api
	s.decisionCfg = cfg
}

// registerDecisionRoutes mounts the ADR-008 section 9.2 REST surface.
func (s *Server) registerDecisionRoutes(rg *gin.RouterGroup) {
	d := rg.Group("/decisions")
	d.POST("/session/proof", RateLimitMiddleware(12, rateLimitMaxKeys, s.clock), s.decisionProof)
	d.POST("/session", RateLimitMiddleware(12, rateLimitMaxKeys, s.clock), s.decisionExchange)
	d.Use(s.decisionGuard())
	d.GET("", s.decisionList)
	d.POST("", s.decisionRaise)
	d.GET("/:id", s.decisionShow)
	d.POST("/:id/answers", s.decisionAnswer)
	d.POST("/:id/outcomes", s.decisionOutcome)
	d.POST("/:id/withdraw", s.decisionWithdraw)
	d.POST("/:id/ack-closed", s.decisionAckClosed)
	d.POST("/:id/ack-attention", s.decisionAckAttention)
	d.POST("/:id/set-aside", s.decisionSetAside)
}

// decisionStatusOK is the success status of a write: 201 for a new event,
// 200 when the service reports an idempotent repeat.
func decisionStatusOK(r service.DecisionResult) int {
	if r.Idempotent {
		return http.StatusOK
	}
	return http.StatusCreated
}
