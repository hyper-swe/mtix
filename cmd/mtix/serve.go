// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"time"

	"github.com/spf13/cobra"

	mtixhttp "github.com/hyper-swe/mtix/internal/api/http"
	"github.com/hyper-swe/mtix/internal/service"
)

// newServeCmd creates the mtix serve command per FR-6.4. Its help names
// only what serve starts: the HTTP server, which also serves the web UI
// and the WebSocket event stream (MTIX-95.14).
func newServeCmd() *cobra.Command {
	var (
		addr     string
		port     int
		insecure bool
	)

	cmd := &cobra.Command{
		Use:   "serve",
		Args:  cobra.NoArgs,
		Short: "Start the mtix HTTP and WebSocket server",
		RunE: func(c *cobra.Command, _ []string) error {
			return runServeCommand(serveRequest{
				Addr: addr, AddrChanged: c.Flags().Changed("addr"), Port: port, InsecureBind: insecure,
			})
		},
	}

	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1",
		"Bind address (default: the api.bind setting, else localhost); a non-loopback address needs --insecure-bind")
	cmd.Flags().BoolVar(&insecure, "insecure-bind", false,
		"Allow a non-loopback bind: the server requires a bearer token, created on first use in the operator-local state directory (NFR-5.2)")
	cmd.Flags().IntVar(&port, "port", 8377, "HTTP port")

	return cmd
}

func runServe(addr string, port int) error {
	return runServeWith(serveConfig(addr, port))
}

// runServeWith starts the HTTP server with a prepared configuration.
func runServeWith(cfg mtixhttp.ServerConfig) error {
	if app.store == nil {
		return fmt.Errorf("not in an mtix project")
	}

	// Mirror parity per FR-15.3 / MTIX-26.1: serve mutations reach the
	// tasks.json mirror without a process exit.
	defer finishServeStep("the final export and backup", wireMirrorExporter(app.logger))

	// MTIX-53: dispatch hooks on every mutation host-side, same as the CLI and
	// MCP server, so a REST/gRPC mutation can fire an exec cold-start. After the
	// mirror wiring so it keeps on-commit slot 0.
	defer wireHookDispatch()()

	clock := func() time.Time { return time.Now().UTC() }

	services := serveServices()
	srv := newServeServer(services, cfg, clock)
	listener, err := srv.Listen()
	if err != nil {
		return err
	}
	defer serveDecisionSessions(srv, listener)()

	// MTIX-232: make this serve discoverable by mtix url; removed on return,
	// which covers clean exit and SIGINT/SIGTERM shutdown.
	host, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		return errors.Join(err, listener.Close())
	}
	defer finishServeStep("the server record to clear", announceServe(serveAnnounceConfig{
		host: host, port: port, now: clock, logger: app.logger,
		instanceID: srv.InstanceID(),
	}))

	fmt.Printf("Starting mtix server at %s\n", listener.Addr())
	return srv.ServeWithGracefulShutdown(listener)
}

func finishServeStep(step string, finish func()) {
	defer mtixhttp.ShutdownNotice(os.Stderr, step)()
	finish()
}

// serveServices builds the services the REST server runs on from the app.
func serveServices() mtixhttp.Services {
	dependencies := service.NewDependencyServiceFromNodeService(app.nodeSvc)
	admin := service.NewAdminService(app.store)
	return mtixhttp.Services{
		Read: mtixhttp.ReadServices{
			Nodes: app.nodeSvc, Background: app.bgSvc, Sessions: app.sessionSvc,
			Agents: app.agentSvc, Config: app.configSvc, Dependencies: dependencies, Admin: admin,
		},
		Write: mtixhttp.WriteServices{
			Nodes: app.nodeSvc, Background: app.bgSvc, Sessions: app.sessionSvc,
			Agents: app.agentSvc, Config: app.configSvc, Dependencies: dependencies, Admin: admin,
		},
	}
}

// newServeServer builds the REST server of `mtix serve` and wires the
// addressed-send push into it: an addressed comment through serve pushes in
// this long-lived process (ADR-007 D21, MTIX-112.20.2).
func newServeServer(services mtixhttp.Services, cfg mtixhttp.ServerConfig, clock func() time.Time) *mtixhttp.Server {
	srv := mtixhttp.NewServer(services, app.logger, cfg, clock)
	srv.SetAddressedSendHook(inProcessAddressedSendHook())
	wireDecisionReader(srv, clock)
	return srv
}

// Without a local session store the board stays readable but cannot be
// changed through the decision routes.
func serveDecisionSessions(srv *mtixhttp.Server, listener net.Listener) func() {
	store, err := mtixhttp.NewDecisionSessions(app.mtixDir)
	if err != nil {
		return func() {}
	}
	stop, err := srv.EnableDecisionSessions(store, listener)
	if err != nil {
		if app.logger != nil {
			app.logger.Warn("web answers unavailable", "reason", err.Error())
		}
		return func() {}
	}
	return func() {
		if closeErr := stop(); closeErr != nil && app.logger != nil {
			app.logger.Warn(decisionStopWarning(closeErr))
		}
	}
}

// wireDecisionReader enables anonymous reads before the local session setup.
func wireDecisionReader(srv *mtixhttp.Server, clock func() time.Time) {
	store := app.store
	if store == nil {
		return
	}
	logger := app.logger
	if logger == nil {
		logger = slog.Default()
	}
	svc, err := service.NewDecisionService(service.NewSQLiteDecisionStore(store), service.DecisionConfig{RequiredLinkKind: app.configSvc.DecisionLinkKind, MaxRefusals: app.configSvc.DecisionMaxRefusals, AwaitingOutcomeDays: app.configSvc.DecisionAwaitingDays, Now: clock, Logger: logger})
	if err != nil {
		logger.Warn("decisions REST routes are off", "error", err)
		return
	}
	config := app.configSvc
	reader := service.NewSQLiteDecisionStore(store)
	srv.SetDecisionReader(svc, mtixhttp.DecisionRESTConfig{RequiredLinkKind: config.DecisionLinkKind, ReadLegacy: func(ctx context.Context, to string) ([]mtixhttp.LegacyDecision, error) {
		if config == nil || !config.DecisionsShowLegacy() {
			return nil, nil
		}
		entries, err := reader.LegacyList(ctx, clock(), config.DecisionsLegacyWindow(), to)
		if err != nil {
			return nil, fmt.Errorf("legacy decisions: %w", err)
		}
		out := make([]mtixhttp.LegacyDecision, 0, len(entries))
		for _, e := range entries {
			out = append(out, mtixhttp.LegacyDecision{EventID: e.EventID, NodeID: e.Ticket, Author: e.Asker, To: e.To, At: e.At, Text: e.Body, ReplyHint: e.Reply})
		}
		return out, nil
	}})
}

// serveConfig builds the HTTP server configuration for `mtix serve`,
// including the build version injected at link time, which /health
// reports (FR-7.3b, MTIX-95.14).
func serveConfig(addr string, port int) mtixhttp.ServerConfig {
	return mtixhttp.ServerConfig{
		Bind:    addr,
		Port:    fmt.Sprintf("%d", port),
		Version: version,
	}
}

func decisionStopWarning(err error) string {
	if errors.Is(err, mtixhttp.ErrDecisionCleanupPending) {
		return "decision registration cleanup pending; it may finish on its own. If web answers are unavailable on the next start, restart mtix serve."
	}
	return "could not remove the decision server registration"
}
