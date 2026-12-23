// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/hyper-swe/mtix/internal/service"
	"github.com/spf13/cobra"
)

// parseLogLevel maps the --log-level value to a slog level; anything other
// than debug, warn or error is info.
func parseLogLevel(logLevel string) slog.Level {
	switch logLevel {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	}
	return slog.LevelInfo
}

func initializeAppLogger(logLevel string) {
	app.logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: parseLogLevel(logLevel),
	}))
}

// persist is false for a diagnose-only command, which writes nothing.
func initializeProcessAuthor(persist bool) error {
	appAuthor, metaAuthor, authErr := resolveProcessAuthor(app.configSvc.AuthorID())
	if authErr != nil {
		return authErr
	}
	app.authorID = appAuthor
	if persist && metaAuthor != "" {
		if setErr := app.store.SetDefaultAuthor(context.Background(), metaAuthor); setErr != nil {
			app.logger.Warn("could not persist author_id to the store; emits use it only via env",
				"error", setErr)
		}
	}
	return nil
}

// Diagnostics do not initialize mutating operator approval state.
func initializeProjectServices(cmd *cobra.Command, mtixDir string) {
	broadcaster := service.NewHub(app.logger)
	clock := func() time.Time { return time.Now().UTC() }

	app.nodeSvc = service.NewNodeService(app.store, broadcaster, app.configSvc, app.logger, clock)
	// A relay-attached store mints provisional children and refuses relay-only
	// roots (FR-21 §7, ADR-003 Addendum C rule 1).
	app.nodeSvc.SetTransports(relayTransportProbe{})
	app.ctxSvc = service.NewContextService(app.store, app.configSvc, app.logger)
	app.promptSvc = service.NewPromptService(app.store, broadcaster, app.logger, clock)
	app.agentSvc = service.NewAgentService(app.store, broadcaster, app.configSvc, app.logger, clock)
	app.sessionSvc = service.NewSessionService(app.store, app.configSvc, app.logger, clock)
	app.bgSvc = service.NewBackgroundService(app.store, app.configSvc, app.logger, clock)
	app.syncSvc = newSyncService(clock, app.syncOptions)
	app.hooksDisp = service.NewHooksDispatcher(app.store, mtixDir, app.logger)
	if !isTopLevelDoctor(cmd) {
		wireWakeScanner(mtixDir)
	}
	if !isTopLevelDoctor(cmd) {
		initializeHookApprovals(cmd, mtixDir)
	}
	setProjectDir(mtixDir) // app.mtixDir and, with a hub, app.payloadWarnings (MTIX-95.12)
}

func isTopLevelDoctor(cmd *cobra.Command) bool {
	return cmd.Name() == "doctor" && (cmd.Parent() == nil || cmd.Parent().Parent() == nil)
}
