// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// newGCCmd creates the mtix gc command per FR-7.3.
func newGCCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "gc",
		Args:  cobra.NoArgs,
		Short: "Run garbage collection (clean expired soft-deletes)",
		RunE: withAutoExport(func(_ *cobra.Command, _ []string) error {
			return runGC()
		}),
	}
}

func runGC() error {
	if app.bgSvc == nil {
		return fmt.Errorf("not in an mtix project")
	}

	ctx := context.Background()
	if err := app.bgSvc.RunScan(ctx); err != nil {
		return err
	}

	if app.jsonOutput {
		data, _ := json.Marshal(map[string]string{"status": "gc_complete"})
		fmt.Println(string(data))
	} else {
		fmt.Println("Garbage collection complete")
	}
	return nil
}

// newVerifyCmd creates the mtix verify command per FR-3.7.
func newVerifyCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "verify [id]",
		Short: "Verify content hash integrity",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			id := ""
			if len(args) > 0 {
				id = args[0]
			}
			return runVerify(id)
		},
	}
}

func runVerify(id string) error {
	if app.nodeSvc == nil {
		return fmt.Errorf("not in an mtix project")
	}

	ctx := context.Background()

	if id != "" {
		// Verify a single node.
		node, err := app.nodeSvc.GetNode(ctx, id)
		if err != nil {
			return err
		}

		if app.jsonOutput {
			return NewOutputWriter(true).WriteJSON(map[string]any{
				"id": id, "content_hash": node.ContentHash, "verified": true,
			})
		}
		fmt.Printf("%s: hash=%s (verified)\n", id, node.ContentHash)
	} else {
		// Full project verification: content hashes and uid uniqueness.
		return runVerifyProject(ctx)
	}
	return nil
}

// newBackupCmd creates the mtix backup command per FR-7.6.
func newBackupCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "backup <path>",
		Short: "Create a backup of the mtix database",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return runBackup(args[0])
		},
	}
}

func runBackup(path string) error {
	if app.store == nil {
		return fmt.Errorf("not in an mtix project")
	}

	ctx := context.Background()
	result, err := app.store.Backup(ctx, path)
	if err != nil {
		return fmt.Errorf("backup failed: %w", err)
	}

	if app.jsonOutput {
		data, _ := json.Marshal(result)
		fmt.Println(string(data))
	} else {
		fmt.Printf("Backup created: %s (%d bytes, verified: %t)\n",
			result.Path, result.Size, result.Verified)
	}
	return nil
}

// newExportCmd creates the mtix export command per FR-6.3.
func newExportCmd() *cobra.Command {
	var format string
	var boardOnly bool

	cmd := &cobra.Command{
		Use:   "export",
		Args:  cobra.NoArgs,
		Short: "Export board and addressed inbox to private JSON",
		Long:  "Export board and addressed inbox to private JSON. Never commit the default output. Use --board-only for a journal-free snapshot; board comments may still contain private text.",
		RunE: func(_ *cobra.Command, _ []string) error {
			return runExportWithInbox(format, !boardOnly)
		},
	}

	cmd.Flags().StringVar(&format, "format", "json", "Export format (json)")
	cmd.Flags().BoolVar(&boardOnly, "board-only", false, "Omit the inbox journal, including for temporary mirror files and pipes")

	return cmd
}

func runExport(format string) error { return runExportWithInbox(format, true) }

func runExportWithInbox(format string, wantInbox bool) error {
	if app.store == nil {
		return fmt.Errorf("not in an mtix project")
	}

	_ = format // Only JSON supported currently.
	ctx := context.Background()

	includeInbox, err := exportIncludesInbox(os.Stdout, app.mtixDir)
	if err != nil {
		return err
	}
	exportData, err := service.NewAdminService(app.store).Export(ctx, includeInbox && wantInbox)
	if err != nil {
		return fmt.Errorf("export: %w", err)
	}

	data, err := json.MarshalIndent(exportData, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal export: %w", err)
	}
	if _, err := fmt.Fprintln(os.Stdout, string(data)); err != nil {
		return fmt.Errorf("write export: %w", err)
	}
	writeExplicitExportNotes(ctx, os.Stderr, exportData)

	return nil
}

// importFlags collects the import command's options (FR-6.3, FR-7.8;
// ADR-003 §6 reconciliation flags).
type importFlags struct {
	mode              string
	force             bool
	recomputeChecksum bool
	forceRename       bool
	confirm           bool
	remapFile         string
	// prefer, theirs and ours settle the tasks whose status, assignee,
	// agent state or wake time differ from the file's (MTIX-95.31.13).
	prefer string
	theirs []string
	ours   []string
}

// newImportCmd creates the mtix import command per FR-6.3 and FR-7.8.
// Imports run through offline/export-import reconciliation (ADR-003 §6):
// incoming provisional nodes are renumbered to clean local numbers, except on a
// relay-attached store, which keeps them, and every incoming uid is validated
// at the import boundary (audit F-3). A relay-attached store or a relay clone
// keeps provisional ids; an incoming id that a different local task already
// holds is refused as a uid conflict with nothing imported, so do not retry,
// keep the store and escalate, because the id is uid-tailed and a holder
// usually means a corrupt or crafted file or an earlier import with
// --force-rename.
func newImportCmd() *cobra.Command {
	var f importFlags

	cmd := &cobra.Command{
		Use:   "import <file>",
		Short: "Import nodes from JSON export",
		Args:  cobra.ExactArgs(1),
		RunE: withAutoExport(func(_ *cobra.Command, args []string) error {
			return runImport(args[0], f)
		}),
	}

	cmd.Flags().StringVar(&f.mode, "mode", "merge",
		"Import mode: merge (refused on a project that syncs with a hub), or replace (DELETES every existing ticket first; typed confirmation required)")
	cmd.Flags().BoolVar(&f.force, "force", false, "Allow importing zero nodes into a non-empty database")
	cmd.Flags().BoolVar(&f.recomputeChecksum, "recompute-checksum", false,
		"Recovery only (MTIX-26.5): replace the file's checksum with one computed over its current content, accepting hand-reconstructed exports")
	cmd.Flags().BoolVar(&f.confirm, "confirm", false,
		"Confirm renumbering in a non-empty live store (ADR-003 \u00a76): incoming provisional nodes, and local tasks "+
			"whose id the file gives to a different task; and a merge that adopts, for two or more tasks of one parent "+
			"created in the same second, another uid and another title (the clones may have numbered the siblings "+
			"differently: the refusal names each pair, copy a local task you want to keep first); without it such an "+
			"import is reported but not applied. "+
			"A relay-attached store or a relay clone keeps provisional ids; an incoming id that a different local task already holds is refused as a uid conflict "+
			"with nothing imported, so do not retry, keep the store and escalate, because the id is uid-tailed and a holder usually means a corrupt or crafted file or an earlier import with --force-rename.")
	cmd.Flags().BoolVar(&f.forceRename, "force-rename", false,
		"On an incoming uid that collides with a different local node, re-stamp the import node with a fresh local uid instead of rejecting (ADR-003 §6)")
	cmd.Flags().StringVar(&f.prefer, "prefer", "",
		"Merge only: for every task whose status, assignee, agent state, wake time or deletion state differs from the file's, "+
			"take the file's values (theirs) or keep yours (ours); without a choice such a merge is reported and writes nothing")
	cmd.Flags().StringSliceVar(&f.theirs, "theirs", nil,
		"Merge only: comma-separated task ids whose differing status, assignee, agent state, wake time and deletion state take the file's values")
	cmd.Flags().StringSliceVar(&f.ours, "ours", nil,
		"Merge only: comma-separated task ids whose differing status, assignee, agent state, wake time and deletion state keep your values")
	cmd.Flags().StringVar(&f.remapFile, "remap-file", "",
		"Write the uid-keyed remap (uid -> new display_path) to this JSON file (ADR-003 §6)")

	return cmd
}

// runImport reads the export file and reconciles it into the open store
// (ADR-003 §6, MTIX-289.1.6). A relay-attached store or a relay clone keeps
// provisional ids; an incoming id that a different local task already holds is
// refused as a uid conflict with nothing imported, so do not retry, keep the
// store and escalate, because the id is uid-tailed and a holder usually means
// a corrupt or crafted file or an earlier import with --force-rename.
func runImport(filePath string, f importFlags) error {
	if app.store == nil {
		return nothingWritten(fmt.Errorf("not in an mtix project"))
	}

	exportData, err := readImportFile(filePath, f)
	if err != nil {
		return nothingWritten(err)
	}

	ctx := context.Background()
	importMode, modeErr := importModeFor(ctx, exportData, f)
	if modeErr != nil {
		return modeErr
	}

	report, result, err := app.store.ImportReconcile(ctx, exportData, importOptions(ctx, importMode, f))

	// The report is loud whether or not the import applied (ADR-003 §6): always
	// surface it, and persist the uid-keyed remap when one was produced.
	var shown sqlite.ReportSource // a nil report must not become a non-nil interface
	if report != nil {
		shown = report
	}
	if reportErr := writeImportReport(shown, f.remapFile); reportErr != nil {
		return reportErr
	}

	if err != nil {
		// Every import error but ErrImportIncomplete leaves the store
		// unchanged (MTIX-95.31.1), so the auto-export is skipped for it.
		if errors.Is(err, sqlite.ErrImportIncomplete) {
			if result != nil {
				reportImportResult(result, exportData.MtixVersion) // it applied: its warnings still show
			}
			return fmt.Errorf("import failed: %w", err)
		}
		return nothingWritten(fmt.Errorf("import failed: %w", err))
	}

	// An import of the tasks.json whose auto-import was refused resolves
	// that refusal, so the auto-export after it rewrites the board
	// (MTIX-95.31.2).
	if app.syncSvc != nil && app.mtixDir != "" {
		if resolveErr := app.syncSvc.ResolveRefusalByImport(app.mtixDir, filePath); resolveErr != nil {
			fmt.Fprintf(os.Stderr, "warning: %v\n", resolveErr)
		}
	}

	reportImportResult(result, exportData.MtixVersion)
	return nil
}

// reportImportResult prints the outcome of an import. The warnings (history
// entries that conflicted or were skipped, and a file last written by an
// older mtix) go to stderr as text lines, or into the --json result's
// warnings list (MTIX-95.31.19.9).
func reportImportResult(result *sqlite.ImportResult, writerVersion string) {
	if msg, older := service.OlderWriterWarning(writerVersion, version, app.configSvc.HistoryExport()); older {
		result.Warnings = append(result.Warnings, msg)
	}
	if app.jsonOutput {
		out, _ := json.Marshal(result)
		fmt.Println(string(out))
		return
	}
	for _, w := range result.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", w)
	}
	fmt.Printf("Import complete: %d created, %d updated, %d skipped, %d deps\n",
		result.NodesCreated, result.NodesUpdated,
		result.NodesSkipped, result.DepsImported)
	if n := result.HistoryAdded + result.HistorySkipped + result.HistoryConflicts + result.HistorySkippedLegacyKey; n > 0 {
		fmt.Printf("History: %d added, %d already present, %d conflicts, %d skipped (legacy key)\n",
			result.HistoryAdded, result.HistorySkipped, result.HistoryConflicts, result.HistorySkippedLegacyKey)
	}
}

// importOptions returns the reconciliation options of an import. A merge
// takes the verified pre-import backup the automatic import takes, once
// every check has passed and just before it writes, and says where it is
// (MTIX-95.31.4).
func importOptions(ctx context.Context, mode sqlite.ImportMode, f importFlags) sqlite.ImportReconcileOptions {
	opts := sqlite.ImportReconcileOptions{
		Mode:        mode,
		Force:       f.force,
		ForceRename: f.forceRename,
		Confirm:     f.confirm,
		Workflow:    workflowResolution(f),
		// A relay-attached store never renumbers a task the relay carries
		// (ADR-003 Addendum C rule 1); an unreadable setting counts as attached.
		KeepProvisional: relayAttachedFrom(relayDirChecked()),
	}
	opts.HoldPush = holdPushForAdoption
	if mode == sqlite.ImportModeMerge && app.syncSvc != nil && app.mtixDir != "" {
		opts.BeforeWrite = func() error {
			backup, err := app.syncSvc.BackupBeforeImport(ctx, app.mtixDir)
			if err != nil {
				return err
			}
			if rel, relErr := filepath.Rel(filepath.Dir(app.mtixDir), backup); relErr == nil {
				backup = rel
			}
			fmt.Fprintf(os.Stderr, "mtix: local database backed up to %s before the merge\n", backup)
			return nil
		}
	}
	return opts
}

// writeRemapFile persists the uid-keyed remap (uid -> new display_path) produced
// by reconciliation to path, when path is non-empty and a remap exists
// (ADR-003 §6 — the remap file external references reconcile against). It
// holds the renumbered provisional nodes, the local tasks a merge renumbers
// because the file holds a different task under their id, and the local
// tasks it moves to the id the file holds them under (MTIX-95.31.4); a node
// without a uid has no key and is left out. A local uid a merge gives up
// for the file's maps to the id its task keeps, so a reference to it still
// resolves (MTIX-95.31.6). A uid the import minted for a local task that
// had none (NewUID) is written only once the import is applied: a run
// without --confirm leaves it out, since the confirmed run mints another
// (MTIX-95.31.9).
func writeRemapFile(path string, report sqlite.ReportSource) error {
	if path == "" {
		return nil
	}
	has, err := report.HasRemap()
	if err != nil {
		return fmt.Errorf("read remap entries: %w", err)
	}
	if !has {
		return nil
	}
	// #nosec G304 -- path is the --remap-file the operator named, written at their request.
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("write remap file %s: %w", path, err)
	}
	w := bufio.NewWriter(out)
	// The remap is streamed to the file one entry at a time, never built in memory.
	err = report.WriteRemap(w)
	if err == nil {
		err = w.Flush()
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("write remap file %s: %w", path, err)
	}
	return nil
}

// newMigrateCmd creates the mtix migrate command.
func newMigrateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "migrate",
		Args:  cobra.NoArgs,
		Short: "Run database migrations",
		RunE: func(_ *cobra.Command, _ []string) error {
			fmt.Println("Database is auto-migrated on startup")
			return nil
		},
	}
}

// importReplaceOp describes what 'mtix import --mode replace' destroys:
// every existing node, replaced by the file's nodes.
func importReplaceOp(ctx context.Context, incoming int) (destructiveOp, error) {
	nodes, err := countRows(ctx, "nodes")
	if err != nil {
		return destructiveOp{}, err
	}
	unread, err := unackedInboxCount(ctx)
	if err != nil {
		return destructiveOp{}, err
	}
	return destructiveOp{
		Command: "mtix import --mode replace",
		Scope:   localScope(ctx),
		Destroys: []destroyCount{
			{Label: "existing tickets (every node, every project, including soft-deleted)", N: nodes},
			unread,
		},
		Consequence: fmt.Sprintf("the store holds exactly the %d node(s) in the import file; "+
			"any ticket not in that file is gone. On a store that never synced, the unacknowledged inbox events "+
			"of every ticket the file lacks go with it (the count above is the most that can be lost)", incoming),
		SnapshotTag: "import-replace",
	}, nil
}

// guardImportReplace runs the MTIX-90 gate for replace mode, which runs
// DELETE FROM nodes before it inserts the file's content, so every ticket
// not in the file is lost. A file the import will reject must not ask
// anyone to confirm a delete first, so the checksum is verified before
// the prompt (the store verifies it again on import).
func guardImportReplace(ctx context.Context, exportData *sqlite.ExportData) error {
	valid, err := sqlite.VerifyExportChecksum(exportData)
	if err != nil {
		return fmt.Errorf("import failed: verify checksum: %w", err)
	}
	if !valid {
		return fmt.Errorf("import failed: checksum verification failed: %w", model.ErrInvalidInput)
	}
	op, err := importReplaceOp(ctx, len(exportData.Nodes))
	if err != nil {
		return err
	}
	_, err = guardDestructive(ctx, os.Stderr, op)
	return err
}
