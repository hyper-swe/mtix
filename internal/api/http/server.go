// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// Package http implements the REST API server for mtix per FR-7.1 and NFR-4.3.
// Uses Gin framework with middleware for CSRF, cache-control, rate limiting,
// and error handling per NFR-5.x requirements.
package http

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/hyper-swe/mtix/internal/web"
)

// ServerConfig holds configuration for the HTTP server per FR-7.1.
type ServerConfig struct {
	Bind      string // Bind address (default 127.0.0.1 per NFR-5.2).
	Port      string // HTTP port (default 6849).
	RateLimit int    // Requests/second per client address (0=disabled per NFR-1.5).
	Version   string // Build version reported by /health (default "dev" per FR-7.3b).

	// InsecureBind is the operator's explicit opt-in to a non-loopback bind
	// (NFR-5.2, MTIX-220).
	InsecureBind bool
	// AuthToken is the bearer token every request must present on a
	// non-loopback bind. It is never logged. Loopback binds ignore it.
	AuthToken string
}

// Server is the main HTTP server for mtix per FR-7.1.
type Server struct {
	router        *gin.Engine
	httpSrv       *http.Server
	config        ServerConfig
	logger        *slog.Logger
	clock         func() time.Time
	startedAt     time.Time
	instanceID    string
	wsHub         *WSHub
	nodeSvc       NodeReader
	nodeWriter    NodeWriter
	bgSvc         BackgroundReader
	bgWriter      BackgroundWriter
	sessionSvc    SessionReader
	sessionWriter SessionWriter
	agentSvc      AgentReader
	agentWriter   AgentWriter
	configSvc     ConfigReader
	configWriter  ConfigWriter
	depSvc        DependencyReader
	depWriter     DependencyWriter
	adminSvc      AdminReader
	adminWriter   AdminWriter
	readOnly      bool
	warnOut       io.Writer // Destination of the network-exposure warning.
	// onAddressedSend requests a push after an addressed comment commits
	// (MTIX-112.20.2); nil means the comment route stays silent about pushing.
	onAddressedSend AddressedSendHook
	// decisionReads and decisionWrites serve /api/v1/decisions (ADR-008 section
	// 9.2, MTIX-219.18). Without a reader every decisions route answers 503,
	// without a writer every change does.
	decisionReads    DecisionReader
	decisionWrites   DecisionWriter
	decisionCfg      DecisionRESTConfig
	decisionInstance *decisionInstance
}

// NewServer creates a new HTTP server with all middleware configured.
// Binds to localhost by default per NFR-5.2; non-localhost binding
// requires explicit configuration and logs a security warning.
// The client address that the request log and ClientIP report is the TCP
// peer: forwarded-address headers are not consulted (MTIX-95.14).
func NewServer(services Services, logger *slog.Logger, config ServerConfig, clock func() time.Time) *Server {
	return newServer(services, logger, config, clock, false)
}

// NewReadOnlyServer builds from read interfaces alone per MTIX-99.1.
// It registers no mutation service; this is the FR-23 precursor.
func NewReadOnlyServer(read ReadServices, logger *slog.Logger, config ServerConfig, clock func() time.Time) *Server {
	return newServer(Services{Read: read}, logger, config, clock, true)
}

func (config ServerConfig) withServeDefaults() ServerConfig {
	if config.Bind == "" {
		config.Bind = "127.0.0.1"
	}
	if config.Port == "" {
		config.Port = "6849"
	}
	if config.Version == "" {
		config.Version = "dev"
	}
	return config
}

func newServer(services Services, logger *slog.Logger, config ServerConfig, clock func() time.Time, readOnly bool) *Server {
	config = config.withServeDefaults()
	if clock == nil {
		clock = time.Now
	}

	if logger == nil {
		logger = slog.Default()
	}
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	// Client address = TCP peer, never X-Forwarded-For or X-Real-IP
	// (MTIX-95.14).
	router.ForwardedByClientIP = false

	hub := NewWSHub(logger)
	go hub.Run()

	s := &Server{
		router:     router,
		config:     config,
		logger:     logger,
		clock:      clock,
		startedAt:  clock(),
		instanceID: rand.Text(),
		wsHub:      hub,

		nodeSvc:       services.Read.Nodes,
		nodeWriter:    services.Write.Nodes,
		bgSvc:         services.Read.Background,
		bgWriter:      services.Write.Background,
		sessionSvc:    services.Read.Sessions,
		sessionWriter: services.Write.Sessions,
		agentSvc:      services.Read.Agents,
		agentWriter:   services.Write.Agents,
		configSvc:     services.Read.Config, configWriter: services.Write.Config,
		depSvc: services.Read.Dependencies, depWriter: services.Write.Dependencies,
		adminSvc: services.Read.Admin, adminWriter: services.Write.Admin, readOnly: readOnly,
		warnOut: os.Stderr,
	}

	s.setupMiddleware()
	s.setupRoutes()

	return s
}

// setupMiddleware configures the middleware stack per NFR-5.x. Panic
// recovery logs no request headers, and every request must carry an
// allowlisted Host header (MTIX-95.14).
func (s *Server) setupMiddleware() {
	s.router.Use(RecoveryMiddleware(s.logger))
	s.router.Use(RequestIDMiddleware())
	s.router.Use(LoggingMiddleware(s.logger))
	s.router.Use(SecurityHeadersMiddleware())
	s.router.Use(CacheControlMiddleware())
	// MTIX-220: on a network bind, authenticate before anything else can
	// answer, so an unauthenticated caller learns nothing (Host, Origin, CSRF).
	if !isLoopbackHost(s.config.Bind) && s.config.AuthToken != "" {
		s.router.Use(AuthMiddleware(s.config.AuthToken))
	}
	s.router.Use(HostAllowlistMiddleware(s.config.Bind))
	s.router.Use(CORSMiddleware(s.config.Bind, s.config.Port))

	if s.config.RateLimit > 0 {
		s.router.Use(RateLimitMiddleware(s.config.RateLimit, rateLimitMaxKeys, s.clock))
	}
}

// setupRoutes mounts all route groups per FR-7.1.
func (s *Server) setupRoutes() {
	// Health check — root-relative per FR-7.3b.
	s.router.GET("/health", s.handleHealth)

	// OpenAPI spec — served at /api/ level, no CSRF per FR-16.4.
	s.router.GET("/api/openapi.yaml", s.handleOpenAPIYAML)
	s.router.GET("/api/openapi.json", s.handleOpenAPIJSON)

	// WebSocket events — root-relative, no CSRF per FR-7.5.
	s.router.GET("/ws/events", s.handleWebSocket)

	// API v1 group with CSRF protection on mutations.
	v1 := s.router.Group("/api/v1")
	v1.Use(CSRFMiddleware())
	if s.readOnly {
		s.registerReadOnlyRoutes(v1)
	} else {
		s.registerNodeRoutes(v1)
		s.registerWorkflowRoutes(v1)
		s.registerQueryRoutes(v1)
		s.registerDepRoutes(v1)
		s.registerAgentRoutes(v1)
		s.registerAdminRoutes(v1)
		s.registerBulkRoutes(v1)
		s.registerDecisionRoutes(v1)
	}

	// Mount embedded SPA UI at root per FR-9.1.
	// Non-API requests fall through to the SPA handler for client-side routing.
	s.mountUI()
}

// mountUI registers the embedded SPA handler as a catch-all.
// If the UI is not embedded (built without web/dist/), this is a no-op.
func (s *Server) mountUI() {
	if !web.HasEmbeddedUI() {
		s.logger.Debug("embedded UI not available, skipping mount")
		return
	}

	spaHandler, err := web.SPAHandler()
	if err != nil {
		s.logger.Warn("failed to create SPA handler", "error", err)
		return
	}

	s.router.NoRoute(gin.WrapH(spaHandler))
	s.logger.Info("mounted embedded UI")
}

// Router returns the Gin engine for testing.
func (s *Server) Router() *gin.Engine {
	return s.router
}

// Start starts the HTTP server and blocks until shutdown. It warns about
// network exposure when the bind address is not loopback: localhost, ::1
// and the rest of 127.0.0.0/8 are loopback (NFR-5.2, MTIX-95.14).
func (s *Server) Start() error {
	listener, err := s.Listen()
	if err != nil {
		return err
	}
	return s.httpSrv.Serve(listener)
}

// Listen prepares the server and binds its address before local registration.
func (s *Server) Listen() (net.Listener, error) {
	host := s.config.Bind
	if host == "localhost" {
		host = "127.0.0.1"
	}
	addr := net.JoinHostPort(host, s.config.Port)

	// NFR-5.2 / MTIX-220: a network bind needs --insecure-bind and a token.
	if err := CheckExposure(s.config.Bind, s.config.InsecureBind, s.config.AuthToken != ""); err != nil {
		return nil, err
	}
	if !isLoopbackHost(s.config.Bind) {
		fmt.Fprintf(s.warnOut, "\n"+
			"WARNING: Serving on %s over plain HTTP. Requests need the bearer token, but the token and\n"+
			"all task data travel unencrypted. Use only on trusted networks (for example a VPN).\n\n",
			addr)
	}

	s.httpSrv = newHTTPServer(addr, s.router, 8*time.Second)

	s.logger.Info("starting HTTP server", "addr", addr, "version", s.config.Version)
	return net.Listen("tcp", addr)
}

func newHTTPServer(addr string, handler http.Handler, limit time.Duration) *http.Server {
	return &http.Server{Addr: addr, Handler: decisionTransport(handler, limit), ReadHeaderTimeout: 10 * time.Second}
}

// ShutdownNotice starts a diagnostic timer, not a deadline. Call the
// returned function when the step finishes to join any pending notice.
func ShutdownNotice(out io.Writer, step string) func() {
	if out == nil {
		out = os.Stderr
	}
	done := make(chan struct{})
	timer := time.AfterFunc(10*time.Second, func() {
		defer close(done)
		fmt.Fprintf(out, "mtix serve: still waiting for %s\n", step)
	})
	return func() {
		if !timer.Stop() {
			<-done
		}
	}
}

// Shutdown drains HTTP requests before closing storage. The caller controls
// cancellation; signal handling waits for writes rather than abandoning them.
func (s *Server) Shutdown(ctx context.Context) error {
	s.logger.Info("initiating graceful shutdown")
	if i := s.decisionInstance; i != nil {
		i.store.closing.Store(true)
	}
	var failure error

	// Close WebSocket hub — disconnects all clients gracefully.
	if s.wsHub != nil {
		s.wsHub.Close()
	}

	// Shut down HTTP server.
	if s.httpSrv != nil {
		stop := ShutdownNotice(s.warnOut, "active HTTP requests to finish")
		err := s.httpSrv.Shutdown(ctx)
		stop()
		if err != nil {
			s.logger.Error("http server shutdown error", "error", err)
			failure = errors.Join(fmt.Errorf("http shutdown: %w", err), s.httpSrv.Close())
		}
	}

	// Close database.
	if s.adminWriter != nil {
		stop := ShutdownNotice(s.warnOut, "the database to close")
		err := s.adminWriter.Close()
		stop()
		if err != nil {
			s.logger.Error("database close error", "error", err)
			failure = errors.Join(failure, fmt.Errorf("database close: %w", err))
		}
	}

	s.logger.Info("shutdown complete")
	return failure
}

// ListenAndServeWithGracefulShutdown starts the server and handles OS signals.
func (s *Server) ListenAndServeWithGracefulShutdown() error {
	listener, err := s.Listen()
	if err != nil {
		return err
	}
	return s.ServeWithGracefulShutdown(listener)
}

// ServeWithGracefulShutdown serves the listener prepared by Listen.
func (s *Server) ServeWithGracefulShutdown(listener net.Listener) error {
	sigCh := make(chan os.Signal, 1)
	signals := []os.Signal{syscall.SIGINT, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	signal.Notify(sigCh, signals...)
	defer signal.Stop(sigCh)
	errCh := make(chan error, 1)
	go func() {
		err := s.httpSrv.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errCh <- err
	}()

	select {
	case sig := <-sigCh:
		s.logger.Info("received signal", "signal", sig)
		return s.Shutdown(context.Background())
	case err := <-errCh:
		return err
	}
}

// InstanceID identifies this launch for the local serve record. It guards
// against a mix-up of servers, not against a hostile local program.
func (s *Server) InstanceID() string { return s.instanceID }

// handleHealth returns server health status per FR-7.3b, including the
// build version from ServerConfig.Version (MTIX-95.14).
func (s *Server) handleHealth(c *gin.Context) {
	peer, _, err := net.SplitHostPort(c.Request.RemoteAddr)
	if err == nil && isLoopbackHost(s.config.Bind) && net.ParseIP(peer).IsLoopback() {
		c.Header("X-Mtix-Serve-Instance", s.instanceID)
	}
	uptime := s.clock().Sub(s.startedAt).Seconds()
	c.JSON(http.StatusOK, gin.H{
		"status":         "ok",
		"version":        s.config.Version,
		"uptime_seconds": int(uptime),
	})
}

// AddressedSendHook runs after an addressed comment has committed (ADR-007
// D21, MTIX-112.20.2). It requests a push of the board's pending events and
// returns a short state word for the response, or "" to say nothing. It must
// return before any network work finishes.
type AddressedSendHook func(ctx context.Context, to string) string

// SetAddressedSendHook wires the post-commit push request of an addressed
// comment. Call it before serving.
func (s *Server) SetAddressedSendHook(h AddressedSendHook) { s.onAddressedSend = h }
