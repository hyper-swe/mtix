// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"bytes"
	"context"
	"crypto/hmac"
	"io"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/hyper-swe/mtix/internal/service"
)

// EnableDecisionSessions enables only the web answer and acknowledgement
// routes on a local server with a decision service. Call before serving.
func (s *Server) EnableDecisionSessions(store *DecisionSessions, listener net.Listener) (func() error, error) {
	svc, ok := s.decisionReads.(*service.DecisionService)
	if !ok || s.readOnly || !isLoopbackHost(s.config.Bind) || s.decisionInstance != nil {
		return nil, errSessionStore
	}
	stop, err := s.publishDecisionInstance(store, listener.Addr())
	if err != nil {
		return nil, err
	}
	s.decisionWrites = svc
	return stop, nil
}

func sessionRequired() error {
	return &DecisionAPIError{Status: http.StatusUnauthorized, Code: codeSessionRequired,
		Msg: "a web answer session is required", Fix: "run mtix decisions open"}
}

// A browser sends a cookie on ordinary reads even in a tab without a secret.
// Without a valid pair, provide only the anonymous view and its own ETag.
func (s *Server) webDecisionGuard(c *gin.Context, read bool) {
	i := s.decisionInstance
	r := c.Request
	if !read && !isCookieRoutePath(c.FullPath()) {
		s.refuseDecision(c, &DecisionAPIError{Status: http.StatusServiceUnavailable, Code: codeDecisionsOff, Msg: "use the command line for this change"})
		return
	}
	cookies := r.CookiesNamed(i.cookieName())
	secrets := r.Header.Values("X-Mtix-Session")
	if len(r.Header.Values("X-Mtix-Frontend-Token")) != 0 {
		s.frontendDecision(c, len(cookies) != 0 || len(secrets) != 0)
		return
	}
	if read {
		if err := s.checkDecisionOrigin(c, nil, true); err != nil {
			s.refuseDecision(c, err)
			return
		}
	} else if !i.exactOrigin(r) {
		s.refuseDecision(c, &DecisionAPIError{Status: http.StatusForbidden, Code: codeOriginMismatch, Msg: "use the exact origin of the local server"})
		return
	}
	if i.hasPair(r, cookies, secrets) && (len(r.Header.Values("Origin")) == 0 || i.exactOrigin(r)) {
		if !read {
			if err := bufferWebRequest(c); err != nil {
				s.refuseDecision(c, err)
				return
			}
		}
		if s.runBoundDecision(c, cookies[0].Value, secrets[0]) {
			return
		}
	}
	if read {
		c.Next()
		return
	}
	s.refuseDecision(c, sessionRequired())
}

func (s *Server) frontendDecision(c *gin.Context, mixed bool) {
	if mixed || s.decisionCfg.Auth == nil || len(c.Request.Header.Values("X-Mtix-Frontend-Token")) != 1 {
		s.refuseDecision(c, sessionRequired())
		return
	}
	p, err := s.authenticateDecision(c)
	if err != nil {
		s.refuseDecision(c, err)
		return
	}
	if p == nil || p.Route != DecisionRouteFrontend {
		s.refuseDecision(c, sessionRequired())
		return
	}
	if err := s.checkDecisionOrigin(c, p, isReadMethod(c.Request.Method)); err != nil {
		s.refuseDecision(c, err)
		return
	}
	c.Set(principalKey, p)
	c.Next()
}

func bufferWebRequest(c *gin.Context) error {
	if len(c.Request.Header.Values("X-Requested-With")) != 1 {
		return sessionRequired()
	}
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxDecisionBody))
	if err != nil {
		return decisionBadBody("request body is unreadable or too large")
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(raw))
	return nil
}

// The same interprocess lock orders revocation, session use and commit.
// Never retry a completed handler on a subsequent file close error.
func (s *Server) runBoundDecision(c *gin.Context, cookie, secret string) bool {
	i := s.decisionInstance
	id, _, ok := strings.Cut(cookie, ".")
	if !ok || !sessionValueOK(id) {
		return false
	}
	ran := false
	var result *decisionDelivery
	err := i.store.lockedContext(c.Request.Context(), false, func(_ *os.Root, state *sessionState) error {
		now, current := i.observe(s.clock())
		session, found := i.sessions[sessionHash(cookie)]
		if !current || !found || session.epoch != state.Epoch || !now.Before(session.expires) ||
			!hmac.Equal([]byte(session.secretHash), []byte(sessionHash(secret))) {
			return errSessionStore
		}
		svc, ok := s.decisionReads.(*service.DecisionService)
		if !ok {
			return errSessionStore
		}
		c.Set(principalKey, &DecisionPrincipal{ID: session.bound.ID(), Kind: "user", Channel: "web", Route: DecisionRouteCookie})
		c.Set(webAPIKey, &boundDecisionAPI{svc, session.bound})
		ran = true
		if !isReadMethod(c.Request.Method) {
			result, _ = i.stage(c, func() error { c.Next(); return nil })
		}
		return nil
	})
	if err != nil && ran {
		s.logger.Warn("could not close the decision session store")
	}
	if !ran {
		return s.sessionWaitFailed(c, err)
	}
	if result == nil {
		c.Next()
	} else {
		s.deliver(c, result)
	}
	return true
}

const webAPIKey = "decision_web_api"

type boundDecisionAPI struct {
	*service.DecisionService
	bound *service.DecisionSession
}

func (s *Server) readerFor(c *gin.Context) DecisionReader {
	if v, ok := c.Get(webAPIKey); ok {
		return v.(*boundDecisionAPI)
	}
	return s.decisionReads
}

func (s *Server) writerFor(c *gin.Context) DecisionWriter {
	if v, ok := c.Get(webAPIKey); ok {
		return v.(*boundDecisionAPI)
	}
	return s.decisionWrites
}

func (a *boundDecisionAPI) Show(ctx context.Context, ref, _ string) (service.DecisionView, error) {
	return a.ShowAs(ctx, a.bound, ref)
}

func (a *boundDecisionAPI) List(ctx context.Context, _ string, f service.DecisionFilter) (service.DecisionPage, error) {
	return a.ListAs(ctx, a.bound, f)
}

func (a *boundDecisionAPI) Answer(ctx context.Context, r service.AnswerRequest) (service.DecisionResult, error) {
	v := r.Answer
	return a.AnswerAs(ctx, a.bound, service.SessionAnswer{Ref: r.Ref, RequestKey: r.RequestKey, Option: v.Option,
		InputValue: v.InputValue, Note: v.Note, OpenedLinks: v.OpenedLinks, Evidence: v.Evidence})
}

func (a *boundDecisionAPI) AckClosed(ctx context.Context, ref, _ string) error {
	return a.AckClosedAs(ctx, a.bound, ref)
}

func (a *boundDecisionAPI) AckAttention(ctx context.Context, ref, _ string) error {
	return a.AckAttentionAs(ctx, a.bound, ref)
}

func (a *boundDecisionAPI) SetAside(ctx context.Context, ref, _ string) error {
	return a.SetAsideAs(ctx, a.bound, ref)
}

func (i *decisionInstance) hasPair(r *http.Request, cookies []*http.Cookie, secrets []string) bool {
	return len(cookies) == 1 && len(secrets) == 1 && sessionValueOK(secrets[0]) && "http://"+r.Host == (DecisionEndpoint{i.record}).Origin()
}
