// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/channel"
	"github.com/hyper-swe/mtix/internal/mcp"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// newMCPCmd creates the mtix mcp command per FR-14.1a.
// Runs the MCP server over stdio (stdin/stdout) for LLM agent integration.
// Logs are written to .mtix/logs/mtix.log — never to stdout — to avoid
// corrupting the JSON-RPC protocol stream.
func newMCPCmd() *cobra.Command {
	var (
		projectDir   string
		channelAgent string
		readOnly     bool
	)

	cmd := &cobra.Command{
		Use:   "mcp",
		Args:  cobra.NoArgs,
		Short: "Run as MCP server over stdio (for LLM agent integration)",
		Long: `Starts mtix as a Model Context Protocol (MCP) server using
stdio transport. JSON-RPC 2.0 messages are read from stdin and
responses are written to stdout.

This command is designed to be invoked by MCP clients such as
Claude Desktop, Cursor, Claude Code, or any MCP-compatible agent.

Use the global -C/--project-dir to specify the project directory. This
allows a single mtix binary to serve multiple projects without relying
on cwd (the mcp-local --project spelling is a deprecated alias):

  mtix mcp -C /path/to/project-a
  mtix mcp --project-dir /path/to/project-b

All logs are redirected to .mtix/logs/mtix.log to prevent
contamination of the protocol stream.

Example MCP client configuration:

  {
    "mcpServers": {
      "mtix": {
        "command": "mtix",
        "args": ["mcp", "-C", "/path/to/your/project"]
      }
    }
  }`,
		PreRunE: func(_ *cobra.Command, _ []string) error {
			if projectDir != "" {
				return os.Chdir(projectDir)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			// --read-only overrides the mcp.read_only config only when passed.
			ro := readOnly
			if !cmd.Flags().Changed("read-only") && app.configSvc != nil {
				ro = app.configSvc.MCPReadOnly()
			}
			return runMCP(channelAgent, ro)
		},
	}

	// Deprecated alias (MTIX-56.4): the directory flag went global as
	// -C/--project-dir so every command can target a project. The old local
	// spelling keeps working for one release; its -C shorthand moved to the
	// global flag with identical semantics, so `mtix mcp -C dir` is unchanged.
	cmd.Flags().StringVar(&projectDir, "project", "",
		"Project directory containing .mtix/ (overrides cwd)")
	_ = cmd.Flags().MarkDeprecated("project", "use the global -C/--project-dir")
	cmd.Flags().StringVar(&channelAgent, "channel-agent", "",
		"Also act as a Claude Code channel (research preview) for this agent id: "+
			"push its new inbox events into the running session (FR-20 \u00a79 rung 4). "+
			"Requires the session to be launched with --channels (or the development "+
			"flag while the preview allowlist applies)")
	cmd.Flags().BoolVar(&readOnly, "read-only", false,
		"Serve only read/query tools; refuse mutations (MTIX-2.1.3). Overrides the "+
			"mcp.read_only config key. Use for untrusted or observer MCP clients.")

	return cmd
}

// registerMCPTools registers every MCP tool category on reg for runMCP and
// returns the primary project it scoped them to. The configured primary
// project is the default for omitted-project queries and creates
// (MTIX-37.5, MP-12/13). The workflow tools get the process author identity
// only when one is configured (mcpToolAuthor, MTIX-95.22).
func registerMCPTools(reg *mcp.ToolRegistry) string {
	primary := "PROJ"
	if app.configSvc != nil {
		if v, err := app.configSvc.Get("prefix"); err == nil && v != "" {
			primary = v
		}
	}
	mcp.RegisterAllTools(reg, mcp.ToolSet{
		Decision:   newMCPDecisionService(),
		Node:       app.nodeSvc,
		Background: app.bgSvc,
		Context:    app.ctxSvc,
		Prompt:     app.promptSvc,
		Dependency: service.NewDependencyServiceFromNodeService(app.nodeSvc),
		Inbox:      newPolicyInboxService(),
		Session:    app.sessionSvc,
		Agent:      app.agentSvc,
		Config:     app.configSvc,
		Sync:       app.syncSvc,
		MtixDir:    app.mtixDir,
		Primary:    primary,
		Author:     mcpToolAuthor(),
		// MTIX-112.20.2: an addressed send pushes in this long-lived process.
		OnAddressedSend: mcpAddressedSendHook(),
		OnReplyWindow:   mcpReplyWindowHook(),
	})
	// MTIX-95.12: warn in the tool result when a mutation's sync event is
	// over the wire cap and a hub is configured.
	reg.SetPayloadWarnings(func() bool { return hubConfigured(app.mtixDir) })
	return primary
}

// mcpToolAuthor returns the author identity the MCP tools record for this
// server (MTIX-95.22): the process identity (app.authorID, MTIX-24) when one
// is configured through MTIX_AUTHOR_ID or the author_id config key, and ""
// otherwise, so the tools keep their "mcp" default instead of the CLI's
// "cli" fallback.
func mcpToolAuthor() string {
	return configuredAuthorID()
}

// configuredAuthorID returns the process identity (app.authorID, MTIX-24)
// when MTIX_AUTHOR_ID or the author_id config key sets one, and "" when only
// the "cli" fallback applies (MTIX-169).
func configuredAuthorID() string {
	if os.Getenv(sqlite.AuthorIDEnv) != "" {
		return app.authorID
	}
	if app.configSvc != nil && app.configSvc.AuthorID() != "" {
		return app.authorID
	}
	return ""
}

// runMCP starts the MCP stdio server with all tools registered.
// Per MTIX-6.1.1: logs go to file, protocol goes to stdout.
func runMCP(channelAgent string, readOnly bool) error {
	if app.store == nil {
		return fmt.Errorf("not in an mtix project (run 'mtix init' first)")
	}

	// Redirect logs to file — stdout is reserved for MCP protocol.
	logger, err := createFileLogger()
	if err != nil {
		return fmt.Errorf("create log file: %w", err)
	}

	// Mirror parity per FR-15.3 / MTIX-26.1: every agent mutation reaches
	// the tasks.json mirror without a process exit.
	defer wireMirrorExporter(logger)()

	// MTIX-53: fire hooks on every mutation host-side (exec cold-start path).
	// After wireMirrorExporter so the mirror keeps on-commit slot 0.
	defer wireHookDispatch()()

	// MTIX-112.20.1: an agent mutation through MCP is real activity.
	defer wireHubActivity()()

	srv := mcp.NewServer(os.Stdin, os.Stdout, logger, version)
	reg := srv.Registry()
	primary := registerMCPTools(reg)

	// MTIX-2.1.3: apply read-only AFTER registration so List/Call gate on scope.
	reg.SetReadOnly(readOnly)

	logger.Info("mtix MCP server starting",
		"version", version,
		"read_only", readOnly,
		"tools", len(reg.List()))

	ctx, cancel := signal.NotifyContext(context.Background(),
		syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// MTIX-56.7: channel mode — the same server that exposes the mtix tools
	// also pushes the agent's inbox into the session (two-way for free: the
	// instructions route handling through mtix_show/mtix_inbox_ack/
	// mtix_annotate). Presence: hold an mtix session for the agent while the
	// pump runs, so wake scripts can arbitrate hot-session vs cold-start; the
	// session-timeout reaper cleans up after a crash.
	if channelAgent != "" {
		srv.DeclareExperimental(channel.ClaudeCapabilityKey, channel.ClaudeInstructions(channelAgent))
		if app.sessionSvc != nil {
			if _, err := app.sessionSvc.SessionStart(ctx, channelAgent, primary); err != nil {
				logger.Warn("channel: presence session start failed", "agent", channelAgent, "error", err)
			} else {
				defer func() {
					if err := app.sessionSvc.SessionEnd(context.Background(), channelAgent); err != nil {
						logger.Warn("channel: presence session end failed", "agent", channelAgent, "error", err)
					}
				}()
			}
		}
		go channel.Pump(ctx, newChannelInboxSource(channelAgent),
			channel.NewClaudeCode(srv.SendNotification), logger)
		logger.Info("channel mode enabled", "agent", channelAgent)
	}

	return srv.Serve(ctx)
}

// createFileLogger creates a logger that writes to .mtix/logs/mtix.log.
// This keeps stdout clean for the MCP JSON-RPC protocol stream.
func createFileLogger() (*slog.Logger, error) {
	mtixDir, err := findMtixDir()
	if err != nil {
		return slog.Default(), nil
	}

	logDir := filepath.Join(mtixDir, "logs")
	if mkErr := os.MkdirAll(logDir, 0o750); mkErr != nil {
		return nil, fmt.Errorf("create log directory: %w", mkErr)
	}

	logPath := filepath.Join(logDir, "mtix.log")
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		return nil, fmt.Errorf("open log file %s: %w", logPath, err)
	}

	return slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})), nil
}

// newMCPDecisionService builds the decision service over the open board store.
func newMCPDecisionService() *service.DecisionService {
	if app.store == nil {
		return nil
	}
	svc, err := service.NewDecisionService(service.NewSQLiteDecisionStore(app.store),
		service.DecisionConfig{RequiredLinkKind: app.configSvc.DecisionLinkKind, MaxRefusals: app.configSvc.DecisionMaxRefusals, AwaitingOutcomeDays: app.configSvc.DecisionAwaitingDays, Now: utcNow})
	if err != nil {
		return nil
	}
	return svc
}
