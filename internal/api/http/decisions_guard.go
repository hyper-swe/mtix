// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
)

const principalKey = "decision_principal"

// frontendRoutes is the three-route allowlist of the front-end route (ADR-008
// section 9.3): method and gin route pattern.
var frontendRoutes = map[string]bool{
	"GET /api/v1/decisions":              true,
	"GET /api/v1/decisions/:id":          true,
	"POST /api/v1/decisions/:id/answers": true,
}

// cookieRouteSuffixes are the mutations that need the web session (ADR-008
// section 6.2): answers and the three local acknowledgements.
var cookieRouteSuffixes = []string{"/answers", "/ack-closed", "/ack-attention", "/set-aside"}

// isDecisionsPath reports whether path is the decisions REST surface.
func isDecisionsPath(path string) bool {
	return path == "/api/v1/decisions" || strings.HasPrefix(path, "/api/v1/decisions/")
}

func isReadMethod(m string) bool { return m == http.MethodGet || m == http.MethodHead }

func isCookieRoutePath(path string) bool {
	for _, suffix := range cookieRouteSuffixes {
		if strings.HasSuffix(path, suffix) {
			return true
		}
	}
	return false
}

// decisionPrincipal returns the principal the guard stored, or nil.
func decisionPrincipal(c *gin.Context) *DecisionPrincipal {
	v, ok := c.Get(principalKey)
	if !ok {
		return nil
	}
	p, _ := v.(*DecisionPrincipal)
	return p
}

// decisionGuard applies ADR-008 section 6 to every decisions route, in this
// order: the loopback rule, whether the server offers the route at all, the
// credential with the front-end allowlist, and the Origin rule of the route
// the caller came in by.
func (s *Server) decisionGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		read := isReadMethod(c.Request.Method)
		if err := s.requireLoopback(c); err != nil {
			s.refuseDecision(c, err)
			return
		}
		if err := s.decisionsOffered(read); err != nil {
			s.refuseDecision(c, err)
			return
		}
		if s.decisionInstance != nil {
			s.webDecisionGuard(c, read)
			return
		}
		p, err := s.authenticateDecision(c)
		if err != nil {
			s.refuseDecision(c, err)
			return
		}
		if p != nil {
			c.Set(principalKey, p)
		}
		if err := s.checkDecisionOrigin(c, p, read); err != nil {
			s.refuseDecision(c, err)
			return
		}
		c.Next()
	}
}

// decisionsOffered refuses a route that this server does not offer: every
// route without a reader, every change without a writer (SetDecisionReader).
func (s *Server) decisionsOffered(read bool) error {
	off := &DecisionAPIError{Status: http.StatusServiceUnavailable, Code: codeDecisionsOff}
	switch {
	case s.decisionReads == nil:
		off.Msg = "decisions are not enabled on this server"
	case !read && s.decisionWrites == nil:
		off.Msg = "decision changes are not enabled on this server"
	default:
		return nil
	}
	return off
}

// refuseDecision answers a guard refusal. It drops the Access-Control-Allow-Origin
// the global CORS middleware may already have set, so a refused origin learns
// nothing and no credentialed CORS is ever offered.
func (s *Server) refuseDecision(c *gin.Context, err error) {
	c.Writer.Header().Del("Access-Control-Allow-Origin")
	handleDecisionError(c, err)
}

func (s *Server) authenticateDecision(c *gin.Context) (*DecisionPrincipal, error) {
	if s.decisionCfg.Auth == nil {
		return nil, nil
	}
	p, err := s.decisionCfg.Auth.Authenticate(c)
	if err != nil {
		return nil, err
	}
	if p != nil && p.Route == DecisionRouteFrontend && !frontendRoutes[c.Request.Method+" "+c.FullPath()] {
		return nil, &DecisionAPIError{Status: http.StatusForbidden, Code: codeNotAllowedViaFront,
			Msg: "this route is not available through a front-end token",
			Fix: "use the CLI or MCP as the asker, or call GET/answers only"}
	}
	return p, nil
}

// requireLoopback refuses a request unless both the listen address and the TCP
// peer are loopback. ADR-008 section 6.1 asks this of changes. Reads follow the
// same rule, and the guard's one call is the only place that says so: a network
// bind has one shared bearer token over plain HTTP, which names no reader. The
// peer is the socket peer, never a forwarded header.
func (s *Server) requireLoopback(c *gin.Context) error {
	peer := net.ParseIP(c.RemoteIP())
	if isLoopbackHost(s.config.Bind) && peer != nil && peer.IsLoopback() {
		return nil
	}
	return &DecisionAPIError{Status: http.StatusForbidden, Code: codeNotLoopback,
		Msg: "decisions are served only when the server listens on loopback and the caller is local",
		Fix: "run mtix serve on 127.0.0.1 and call it from the same machine"}
}

// checkDecisionOrigin applies the Origin rule of the route (section 6.3).
func (s *Server) checkDecisionOrigin(c *gin.Context, p *DecisionPrincipal, read bool) error {
	origin := c.Request.Header.Get("Origin")
	mismatch := &DecisionAPIError{Status: http.StatusForbidden, Code: codeOriginMismatch,
		Msg: "the request Origin is not accepted for this route",
		Fix: "send the exact origin this server listens on"}
	if p != nil && p.Route == DecisionRouteFrontend {
		if origin == p.FrontendOrigin {
			return nil
		}
		return mismatch
	}
	if s.isExactOwnOrigin(origin) {
		return nil
	}
	// An empty Origin is a non-browser caller. The cookie route never takes it
	// for a mutation; reads and the asker routes (raise, outcome, withdraw)
	// accept it, and any Origin that is present must be our own.
	cookieRoute := (p != nil && p.Route == DecisionRouteCookie) || isCookieRoutePath(c.Request.URL.Path)
	if origin == "" && (read || !cookieRoute) {
		return nil
	}
	return mismatch
}

// isExactOwnOrigin reports whether origin is exactly the scheme, host and port
// this server listens on: http, the bind host or a loopback alias of it, and
// the configured port (an absent port means 80). Other loopback ports are not
// own.
func (s *Server) isExactOwnOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || origin != "http://"+u.Host {
		return false
	}
	host := u.Hostname()
	if strings.Contains(host, ":") && !strings.HasPrefix(u.Host, "[") {
		return false
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	if port != s.config.Port {
		return false
	}
	if bindNamesServer(s.config.Bind) && strings.EqualFold(host, s.config.Bind) {
		return true
	}
	return isLoopbackHost(s.config.Bind) &&
		(strings.EqualFold(host, "localhost") || host == "127.0.0.1" || host == "::1")
}
