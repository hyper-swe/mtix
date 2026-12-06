// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/service"
)

// newSyncCmd creates the mtix sync command for diagnosing and fixing
// drift between the SQLite database and .mtix/tasks.json per FR-15.
func newSyncCmd() *cobra.Command {
	var fix bool

	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Check or fix sync between SQLite and tasks.json (FR-15)",
		Long: `Without subcommand: compare the SQLite database with .mtix/tasks.json and
report any drift. Use --fix to re-export the database to tasks.json,
resolving any discrepancies. The report also shows whether the automatic
import of a changed tasks.json is enabled (sync.auto_sync) and the last
automatic import mtix refused, with its reason.

With subcommand (FR-18 / MTIX-15): manage the BYO Postgres sync hub.
See 'mtix sync init --help' and 'mtix sync clone --help'.`,
		Args: syncExactArgs(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSync(cmd, fix)
		},
	}

	cmd.Flags().BoolVar(&fix, "fix", false,
		"Re-export database to tasks.json to resolve drift")

	// FR-18 subcommands. Each is a thin cobra wrapper around the
	// transport + reconcile data layer that landed in MTIX-15.3-15.6.
	cmd.AddCommand(
		newSyncInitCmd(),
		newSyncCloneCmd(),
		newSyncPushCmd(),
		newSyncPullCmd(),
		newSyncStatusCmd(),
		// MTIX-95.11: read-only view of the pulled-event quarantine.
		newSyncQuarantineCmd(),
		newSyncDoctorCmd(),
		newSyncConflictsCmd(),
		newSyncReconcileCmd(),
		newSyncDaemonCmd(),
		newSyncBackupCmd(),
		newSyncBackfillCmd(),
		newSyncMigrateCmd(),
		newSyncMarkRestoredCmd(),
		newSyncRepairUIDsCmd(),
		newSyncCollisionsCmd(),
		newSyncRelayCmd(),
		// MTIX-95.6: re-derive workflow state from the local event log.
		newSyncRepairCmd(),
		newSyncHardenCmd(),
	)

	return cmd
}

// runSync reports drift and the auto-import state (FR-15, MTIX-95.31.2)
// and, with fix, rewrites tasks.json from the database. --fix works even
// when tasks.json cannot be compared (missing, or not parseable, such as a
// board with git conflict markers): it then warns and rewrites it.
func runSync(cmd *cobra.Command, fix bool) error {
	if app.syncSvc == nil {
		return fmt.Errorf("not in an mtix project")
	}

	ctx := cmd.Context()

	report, err := app.syncSvc.Compare(ctx, app.mtixDir)
	switch {
	case err != nil && !fix:
		return fmt.Errorf("compare: %w", err)
	case err != nil:
		fmt.Fprintf(os.Stderr, "warning: compare: %v; rewriting tasks.json from the database\n", err)
	case app.jsonOutput:
		data, marshalErr := json.MarshalIndent(report, "", "  ")
		if marshalErr != nil {
			return fmt.Errorf("marshal report: %w", marshalErr)
		}
		fmt.Println(string(data))
	default:
		printSyncReport(report)
	}

	// --fix always re-exports the database, even when the report says
	// InSync=true. This refreshes both sentinel hash files and the meta
	// last_export_hash, clearing the conflict-detection warning that
	// AutoImport otherwise emits when the sentinels are stale despite
	// content being equivalent (MTIX-11). It rewrites tasks.json even while
	// an auto-import of it is pending, resolving that refusal (MTIX-95.31.2).
	if fix {
		exportErr := app.syncSvc.ForceExport(ctx, app.mtixDir)
		if errors.Is(exportErr, service.ErrExportLockBusy) {
			// MTIX-342: the sync lock stayed busy, tasks.json was NOT rewritten.
			// No success line; --json reports written=false; the error exits non-zero.
			return reportSyncFixSkipped(exportErr)
		}
		if exportErr != nil {
			return fmt.Errorf("fix: %w", exportErr)
		}
		return reportSyncFixWritten(report)
	}

	return nil
}

// syncFixResult is the --json outcome of mtix sync --fix: written is true
// only when tasks.json was rewritten (MTIX-342).
type syncFixResult struct {
	Written bool   `json:"written"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

// reportSyncFixSkipped reports a --fix whose rewrite was skipped because the
// sync lock stayed busy (MTIX-342): --json prints written=false with the
// reason, and the returned error (printed by main, exit non-zero) says
// tasks.json was not rewritten and how to retry.
func reportSyncFixSkipped(exportErr error) error {
	if app.jsonOutput {
		result := syncFixResult{Reason: "sync_lock_busy", Message: exportErr.Error()}
		if err := printJSON(result); err != nil {
			return err
		}
	}
	return fmt.Errorf("fix: %w", exportErr)
}

// reportSyncFixWritten prints the success line (or, with --json, written=true)
// after tasks.json was rewritten (MTIX-342).
func reportSyncFixWritten(report *service.SyncReport) error {
	switch {
	case app.jsonOutput:
		return printJSON(syncFixResult{Written: true})
	case report != nil && report.InSync:
		fmt.Println("Sentinels refreshed: tasks.json re-exported from database.")
	default:
		fmt.Println("Sync fixed: tasks.json updated from database.")
	}
	return nil
}

// printSyncReport prints the drift report and the auto-import state
// (MTIX-95.31.2).
func printSyncReport(report *service.SyncReport) {
	printDrift(report)
	printAutoImportState(report.AutoImport)
}

// printAutoImportState prints whether sync.auto_sync leaves auto-import on,
// the value as configured, and the last auto-import mtix refused
// (MTIX-95.31.2).
func printAutoImportState(state service.AutoImportState) {
	switch {
	case state.SettingError != "":
		fmt.Printf("Auto-import: enabled (sync.auto_sync: %q is neither true nor false, so the default applies; "+
			"fix it with: mtix config set sync.auto_sync true|false)\n", state.Setting)
	case state.Enabled:
		fmt.Printf("Auto-import: enabled (sync.auto_sync: %s)\n", state.Setting)
	default:
		fmt.Printf("Auto-import: disabled (sync.auto_sync: %s): tasks.json is still exported, and a changed "+
			"tasks.json is imported automatically only into a store that holds no tasks\n", state.Setting)
	}
	refusal := state.LastRefusal
	if refusal == nil {
		fmt.Println("Last auto-import refusal: none")
		return
	}
	status := "no longer pending"
	switch {
	case refusal.Pending:
		status = "pending"
	case refusal.ResolvedAt != "":
		status = "resolved " + refusal.ResolvedAt
	}
	fmt.Printf("Last auto-import refusal: %s (%s): %s\n", refusal.RefusedAt, status, refusal.Reason)
}

// printDrift prints whether the node ids of SQLite and tasks.json agree.
// MTIX-95.31.4: never "In sync" while an auto-import of tasks.json is
// pending, which the headline says, or while an id is held under different
// uids, which it lists.
func printDrift(report *service.SyncReport) {
	refusal := report.AutoImport.LastRefusal
	switch {
	case refusal != nil && refusal.Pending:
		fmt.Printf("OUT OF SYNC: tasks.json changed and has not been imported (the last auto-import refusal, below, is pending)\n")
	case report.InSync:
		fmt.Printf("In sync: %d nodes in both SQLite and tasks.json\n",
			report.DBNodeCount)
		return
	default:
		fmt.Printf("OUT OF SYNC\n")
	}
	fmt.Printf("  SQLite:     %d nodes\n", report.DBNodeCount)
	fmt.Printf("  tasks.json: %d nodes\n", report.FileNodeCount)

	if len(report.OnlyInFile) > 0 {
		fmt.Printf("  Only in tasks.json (%d):\n", len(report.OnlyInFile))
		for _, id := range report.OnlyInFile {
			fmt.Printf("    - %s\n", id)
		}
	}
	if len(report.OnlyInDB) > 0 {
		fmt.Printf("  Only in SQLite (%d):\n", len(report.OnlyInDB))
		for _, id := range report.OnlyInDB {
			fmt.Printf("    - %s\n", id)
		}
	}
	if len(report.DifferentUID) > 0 {
		fmt.Printf("  Another uid in tasks.json (%d):\n", len(report.DifferentUID))
		for _, id := range report.DifferentUID {
			fmt.Printf("    - %s\n", id)
		}
	}
}
