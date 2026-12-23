// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/hooks"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// routedKey is a context key indicating the command was handled via routing.
type routedKeyType struct{}

// withRouted returns a context marked as having been routed to the server.
func withRouted(ctx context.Context) context.Context {
	return context.WithValue(ctx, routedKeyType{}, true)
}

// isRouted checks if the command was handled via server routing.
func isRouted(ctx context.Context) bool {
	v, _ := ctx.Value(routedKeyType{}).(bool)
	return v
}

// appContext holds shared state for all commands.
// Initialized in PersistentPreRunE, available to all subcommands.
type appContext struct {
	store *sqlite.Store
	// historyGuard evaluates the history.export rollout guard (MTIX-95.31.19.6).
	historyGuard historyExportGuard
	nodeSvc      *service.NodeService
	ctxSvc       *service.ContextService
	promptSvc    *service.PromptService
	agentSvc     *service.AgentService
	sessionSvc   *service.SessionService
	bgSvc        *service.BackgroundService
	configSvc    *service.ConfigService
	syncSvc      *service.SyncService
	syncOptions  syncServiceOptions // constructor dependencies for focused CLI tests
	hooksDisp    *service.HooksDispatcher
	wakeScanner  *service.WakeScanner // nil until this host has a registered identity (MTIX-112.17.37)
	logger       *slog.Logger
	daemonLog    *daemonLogRotator // the daemon's own size-capped log, set by installDaemonLogger (MTIX-259.2)
	jsonOutput   bool
	staleReason  string         // command-local unverified auto-import freshness, reset on each pre-run
	outputScope  freshnessScope // explicit command mode; unknown commands receive no read metadata
	mtixDir      string         // Path to .mtix directory, set during initApp.
	// firstRunErr holds a refused host first-run record until a command that
	// needs operator state reports it, once per process.
	firstRunErr error
	authorID    string // Resolved author identity for this process (MTIX-24): MTIX_AUTHOR_ID > author_id config > "cli".
	// payloadWarnings collects mutation-time wire-cap warnings when a hub is
	// configured; nil otherwise (MTIX-95.12, sync_payload_warning.go).
	payloadWarnings *sqlite.PayloadWarnings
	// decisionEnv replaces the real terminal, environment and evidence sources
	// of mtix decisions; nil means the real process (MTIX-219.9). Tests inject it.
	decisionEnv *decisionEnv
	// detachedSpawn starts the push child of an addressed send (MTIX-112.20.2);
	// nil means spawnDetached. Tests inject it so no process is started.
	detachedSpawn func(exe, projectDir string, argv []string) error
	// relayOpen opens the relay stack for a pass (MTIX-112.20.2); nil means
	// openRelayStack. Tests inject a stack that fails after it opened.
	relayOpen func() (relayStack, error)
}

// global app context set during PersistentPreRunE.
var app appContext

// newRootCmd creates the root Cobra command for mtix per NFR-4.2.
// Persistent flags: --json, --log-level.
// Build-time variables injected via ldflags: version, commit, date.
func newRootCmd() *cobra.Command {
	var (
		logLevel   string
		projectDir string
	)

	rootCmd := &cobra.Command{
		Use:   "mtix",
		Short: "AI-native micro issue manager for code-generating LLMs",
		Long: `mtix (micro-tix) is a hierarchical task management system designed
for safety-critical environments where LLM coding agents operate.

It provides micro issue tracking with infinite-depth decomposition,
prompt chain propagation, and multi-agent orchestration.`,
		Version: fmt.Sprintf("%s (commit: %s, built: %s)", version, commit, date),
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			// Global -C/--project-dir (FR-20 / MTIX-56.4): git -C semantics —
			// an effective working-directory change applied before ANYTHING
			// resolves .mtix (store init, recover, plugin install), so a
			// polyglot agent can target any project without cd and relative
			// paths in hook configs resolve against the target project.
			if err := applyProjectDir(cmd, projectDir); err != nil {
				return err
			}
			return persistentPreRun(cmd, args, logLevel)
		},
		PersistentPostRunE: rootPostRun,
		SilenceUsage:       true,
		SilenceErrors:      true,
	}

	rootCmd.PersistentFlags().BoolVar(&app.jsonOutput, "json", false,
		"Output in JSON format")
	rootCmd.PersistentFlags().StringVar(&logLevel, "log-level", "",
		"Override logging level (debug, info, warn, error)")
	rootCmd.PersistentFlags().StringVarP(&projectDir, "project-dir", "C", "",
		"Run as if mtix was started in <dir> (the project containing .mtix/), like git -C")

	registerRootCommands(rootCmd)
	wrapFreshnessCompletion(rootCmd)

	return rootCmd
}

// applyProjectDir applies the global -C/--project-dir. An attach verb never
// fails on it (hooks always exit 0, ADR-007 §6.5): the failure is reported
// and alerted, and the verb is skipped.
func applyProjectDir(cmd *cobra.Command, projectDir string) error {
	if projectDir == "" {
		return nil
	}
	err := os.Chdir(projectDir)
	if err == nil {
		return nil
	}
	if isAttachCommand(cmd) {
		abortAttachVerb(cmd, fmt.Sprintf("mtix attach %s: --project-dir: %v; messages stay in the inbox (mtix inbox)", cmd.Name(), err))
		return nil
	}
	return fmt.Errorf("--project-dir: %w", err)
}

// persistentPreRun handles the PersistentPreRunE logic for the root command.
// Extracted from newRootCmd to reduce cognitive complexity.
func persistentPreRun(cmd *cobra.Command, args []string, logLevel string) error {
	app.staleReason = ""
	app.outputScope = commandFreshness(cmd, args)
	if err := validateInboxCountFlags(cmd); err != nil {
		return err
	}
	// Skip store init for commands that don't need it. recover (MTIX-26.5)
	// must run when the database is too damaged for the store to open.
	if skipsStoreInit(cmd) {
		return nil
	}

	// Plugin install works without a .mtix/ directory.
	if cmd.Name() == "install" && cmd.Parent() != nil && cmd.Parent().Name() == "plugin" {
		// Try to init app for config access, but don't fail if .mtix/ is missing.
		_ = initApp(cmd, logLevel)
		return nil
	}

	// Check for running server and route through REST API per FR-14.1b.
	if port := shouldRouteToServer(cmd); port > 0 {
		if err := routeToServer(cmd, args, port); err != nil {
			return err
		}
		cmd.SetContext(withRouted(cmd.Context()))
		return nil
	}

	if err := initApp(cmd, logLevel); err != nil {
		return err
	}

	autoImportForCommand(cmd)

	return nil
}

// autoImportForCommand retains ordinary startup import handling while count
// polls the current durable journal without reconciling board data (FR-15.2).
func autoImportForCommand(cmd *cobra.Command) {
	// Auto-import tasks.json if hash changed (FR-15.2).
	// Skip for excluded commands per FR-15.2c.
	if app.syncSvc != nil && app.mtixDir != "" && !shouldSkipAutoImport(autoImportCommandPath(cmd)) && !isInboxCountCommand(cmd) && !isInboxHistoryCommand(cmd) {
		runCommandAutoImport(cmd)
	}
}

// skipsStoreInit bypasses ordinary application store startup. Version, help and
// permission recovery open no board store; top-level recover reads the damaged
// store for salvage. The attach predicate reads identity; session-start drains
// and pi wait use guarded existing-store opens, as does each dispatcher board
// pass. Attach always exits 0. These enrolment checks do not hold the lock
// across in-flight operations
// (ADR-007 §6.5, A5, MTIX-112.17.16.21).
func skipsStoreInit(cmd *cobra.Command) bool {
	switch cmd.Name() {
	case "version", "help", "recover":
		return true
	}
	return isAttachCommand(cmd) || isDispatcherCommand(cmd) || autoImportCommandPath(cmd) == "decisions open"
}

// initApp initializes the application context: logger, store, services.
func initApp(cmd *cobra.Command, logLevel string) error {
	initializeAppLogger(logLevel)
	if !isTopLevelDoctor(cmd) {
		app.firstRunErr = hooks.RecordFirstRun()
		if app.firstRunErr != nil {
			app.logger.Debug("host first run not recorded", "error", app.firstRunErr)
		}
	}

	// Find .mtix directory.
	mtixDir, err := findMtixDir()
	if err != nil {
		// Not initialized yet — some commands (like init) work without store.
		app.logger.Debug("no .mtix directory found", "error", err)
		return nil
	}

	// Load config.
	configPath := filepath.Join(mtixDir, "config.yaml")
	app.configSvc, err = service.NewConfigService(configPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if isDaemonRunCommand(cmd) {
		installDaemonLogger(mtixDir, logLevel, app.configSvc) // MTIX-259.2: before any service takes app.logger
	}

	// A running or interrupted worktree enrolment owns the board: refuse before
	// anything creates a store in the data directory it moved (MTIX-112.17.16).
	if guardErr := service.CheckEnrolGuard(mtixDir, isTopLevelDoctor(cmd)); guardErr != nil {
		return guardErr
	}

	// Doctor prints its enrolment rows without creating or opening a store while
	// the marker is torn or the lock cannot be probed (MTIX-112.17.16.21.2).
	if isTopLevelDoctor(cmd) && doctorMustNotOpenStore(mtixDir) {
		app.mtixDir = mtixDir // the enrolment rows are registered from it; no store is opened
		return nil
	}

	// Ensure data directory exists (FR-15.2a: fresh clone has no .mtix/data/).
	dbDir := filepath.Join(mtixDir, "data")
	if mkErr := os.MkdirAll(dbDir, 0755); mkErr != nil {
		return fmt.Errorf("create data directory: %w", mkErr)
	}

	// Open SQLite store.
	if onlyDiagnoses(cmd) {
		app.store, err = sqlite.NewForDiagnosis(dbDir, app.logger, decisionTransports(mtixDir))
	} else {
		app.store, err = openProjectStore(dbDir, mtixDir, app.logger)
	}
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}

	// MTIX-95.31.19.5: history.export (default off) decides whether exports
	// carry task history; the store reads it per export.
	app.store.SetHistoryExportSource(app.configSvc.HistoryExport)
	app.store.SetHistoryLimitSource(app.configSvc.HistoryMaxEntries) // MTIX-95.31.19.4: unset by default
	app.store.SetWriterVersion(version)
	app.store.SetProgressWeightedSource(app.configSvc.ProgressWeighted) // MTIX-294, FR-5.8
	// MTIX-95.31.19.6: turning history.export on is refused while an older mtix is detected.
	app.historyGuard = service.NewHistoryExportGuardService(app.store, guardClock)
	app.configSvc.SetHistoryExportGuard(func() (service.HistoryGuardReport, error) {
		return app.historyGuard.Evaluate(context.Background())
	})

	if authErr := initializeProcessAuthor(!onlyDiagnoses(cmd)); authErr != nil {
		return authErr
	}

	initializeProjectServices(cmd, mtixDir)

	return nil
}

// The zero value retains production dependencies; tests may override retry elapsed time.
type syncServiceOptions struct {
	retryClock func() time.Time
}

// newSyncService wires the tasks.json sync service (FR-15) for the opened
// store, reading the sync.auto_sync switch from the project config
// (MTIX-95.31.2).
func newSyncService(clock func() time.Time, options syncServiceOptions) *service.SyncService {
	svc := service.NewSyncService(app.store, app.logger, clock, options.retryClock)
	svc.SetAutoSyncConfig(app.configSvc)
	svc.SetBinaryVersion(version)
	svc.SetHubEvidenceSource(collectHubEvidence) // MTIX-107.31.7, MTIX-107.31.8
	svc.SetHistoryExportSource(app.configSvc.HistoryExport)
	svc.SetJSONNotices(app.jsonOutput)
	return svc
}

// resolveProcessAuthor resolves this process's author identity (MTIX-24).
// appAuthor is never empty (used for CLI-layer defaults such as a node's
// creator): MTIX_AUTHOR_ID env > author_id config > "cli". metaAuthor is the
// config-derived value to persist as the store's emit default ("" when config
// sets none — emits then fall back to the env or "cli"). An explicitly-set env
// or config value that violates the FR-18.7 grammar is a loud error rather than
// being silently normalized.
func resolveProcessAuthor(configAuthor string) (appAuthor, metaAuthor string, err error) {
	if configAuthor != "" && !model.IsValidAuthorID(configAuthor) {
		return "", "", fmt.Errorf("config author_id %q is invalid: must match ^[a-z0-9_-]{1,64}$", configAuthor)
	}
	metaAuthor = configAuthor // may be ""

	if env, ok := os.LookupEnv(sqlite.AuthorIDEnv); ok && env != "" {
		if !model.IsValidAuthorID(env) {
			return "", "", fmt.Errorf("%s %q is invalid: must match ^[a-z0-9_-]{1,64}$", sqlite.AuthorIDEnv, env)
		}
		return env, metaAuthor, nil
	}
	if configAuthor != "" {
		return configAuthor, metaAuthor, nil
	}
	return "cli", metaAuthor, nil
}

// closeApp releases resources when the command completes.
// closeOnce ensures closeApp is idempotent — safe to call from both
// PersistentPostRunE and defer in main(). Without this, a double-close
// would occur on the happy path (PersistentPostRunE + defer).
var closeOnce sync.Once

func closeApp() error {
	var closeErr error
	closeOnce.Do(func() {
		if app.store != nil {
			closeErr = app.store.Close()
		}
	})
	return closeErr
}

// resetCloseOnce resets the sync.Once for testing. Must only be called
// from test code to allow multiple closeApp() calls across test cases.
func resetCloseOnce() {
	closeOnce = sync.Once{}
}

// findMtixDir walks up from the current directory looking for .mtix/.
func findMtixDir() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("get working directory: %w", err)
	}

	for {
		candidate := filepath.Join(dir, ".mtix")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}

	return "", fmt.Errorf(".mtix directory not found (run 'mtix init' first)")
}

// shouldSkipAutoImport returns true for commands that must not trigger
// auto-import per FR-15.2c (avoids circular dependencies and init
// conflicts). It matches the command path below the root (MTIX-95.31.2),
// so "sync" is mtix sync itself, and a subcommand that shares a name, such
// as mtix sync init, still auto-imports.
func shouldSkipAutoImport(commandPath string) bool {
	switch commandPath {
	case "sync quarantine acknowledge", "decisions open":
		// The local receipt must not import unrelated board changes.
		return true
	case "init", "export", "import", "help", "version", "migrate", "sync", "sync status", "sync doctor", "doctor":
		return true
	}
	return false
}

// autoImportCommandPath returns cmd's path below the root command, for
// example "sync init" for mtix sync init (MTIX-95.31.2).
func autoImportCommandPath(cmd *cobra.Command) string {
	root := cmd.Root()
	if root == cmd {
		return cmd.Name()
	}
	return strings.TrimPrefix(cmd.CommandPath(), root.Name()+" ")
}

// withAutoExport wraps a command's RunE to always trigger auto-export after
// execution, regardless of whether RunE returns an error. This is critical
// because Cobra skips PersistentPostRunE when RunE errors — but the DB
// mutation may have already committed. Per FR-15.3b, export failure must
// not cause the primary command to fail. The one exception is an error the
// command marked as raised before it wrote anything (nothingWrittenError,
// MTIX-95.31.1): then the store is unchanged and the export is skipped, so
// a refused command leaves .mtix/tasks.json and its hash as they were.
func withAutoExport(fn func(cmd *cobra.Command, args []string) error) func(cmd *cobra.Command, args []string) error {
	return func(cmd *cobra.Command, args []string) error {
		runErr := fn(cmd, args)
		var unchanged *nothingWrittenError
		if errors.As(runErr, &unchanged) {
			return runErr
		}
		if app.syncSvc != nil && app.mtixDir != "" {
			if exportErr := app.syncSvc.AutoExport(cmd.Context(), app.mtixDir); exportErr != nil {
				if app.logger != nil {
					app.logger.Warn("auto-export failed", "error", exportErr)
				}
			}
		}
		return runErr
	}
}

// isMutationCommand returns true for commands that modify data and should
// trigger auto-export per FR-15.3.
func isMutationCommand(cmdName string) bool {
	switch cmdName {
	case "create", "update", "done", "cancel", "decompose", "reopen",
		"unblock", "delete", "undelete", "claim", "unclaim", "defer", "rerun",
		"restore", "import", "prompt", "annotate", "resolve-annotation",
		"comment", "dep", "micro", "gc", "register":
		return true
	}
	return false
}

// historyExportGuard is the service the doctor row and config set call to
// evaluate the history.export rollout guard.
type historyExportGuard interface {
	Evaluate(ctx context.Context) (service.HistoryGuardReport, error)
}

// guardClock is the clock the guard uses: the wall clock, UTC.
func guardClock() time.Time { return time.Now().UTC() }
