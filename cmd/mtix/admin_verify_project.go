// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// errVerifyNotProven is returned after the report is printed when verify found
// a mismatch or a node it could not check (exit 2, MTIX-368). main prints no
// error line for it.
var errVerifyNotProven = errors.New("verify: a check failed or could not be made; see the report")

// newVerifyCmd creates the mtix verify command per FR-3.7.
func newVerifyCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "verify [id]",
		Short: "Verify content hash integrity",
		Long: `Compare the stored content hash of every task, or of one task, with its content,
and check that no two tasks share a uid. Without an id, SQLite's integrity_check
runs as well. Content hashes of soft-deleted tasks are not checked.

Exit codes: 0 everything was checked and matches; 1 the check could not run, or
the task was not found; 2 a hash differs, a uid is shared, or a task has no
stored hash and so could not be checked; 4 the database is damaged, also when
that shows while one task is read. The report is printed first for 0 and 2, and
for 4 when verify itself found the damage; when mtix refuses to open a damaged
database, also exit 4, there is no report.

Compare a task with a hash mismatch with a backup or the git history of
.mtix/tasks.json first. Do not edit it to clear the mismatch: an edit stores a
new hash over the changed text.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// A running server has answered already, and its report is printed.
			if ctx := cmd.Context(); ctx != nil && isRouted(ctx) {
				return nil
			}
			return runVerify(verifyTarget(args))
		},
	}
}

// verifyTarget returns the node id of the arguments, "" for the whole board.
func verifyTarget(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// runVerify checks one node, or the whole board for an empty id (FR-3.7).
func runVerify(id string) error {
	if app.store == nil {
		return fmt.Errorf("not in an mtix project")
	}
	report, err := service.NewAdminService(app.store).Verify(context.Background(), id)
	if err != nil {
		return err
	}
	return finishVerify(report)
}

// finishVerify prints the whole report, then returns the error that carries
// the exit code: 0 proven, 2 not proven, 4 damaged (MTIX-368). The local check
// and the answer of a running server both end here.
func finishVerify(report *service.IntegrityReport) error {
	if app.jsonOutput {
		if err := NewOutputWriter(true).WriteJSON(report); err != nil {
			return err
		}
	} else {
		printVerifyReport(report)
	}
	switch {
	case report.Damaged():
		return fmt.Errorf("stop writing to this database; run 'mtix recover' (read-only salvage) or restore a backup: %w",
			model.ErrCorrupted)
	case !report.Verified:
		return errVerifyNotProven
	default:
		return nil
	}
}

// printVerifyReport writes the report as text. Ids come from synced boards, so
// each one is printed as a safe line (MTIX-187.7).
func printVerifyReport(report *service.IntegrityReport) {
	if report.ID != "" {
		fmt.Printf("Checked %s\n", format.SafeLine(report.ID))
	} else {
		fmt.Printf("Checked %d nodes\n", report.TotalNodes)
	}
	if report.Damaged() {
		fmt.Printf("INTEGRITY FAILURE: the database is damaged: %s\n", format.SafeLine(report.Status))
	}
	if report.Unfinished != "" {
		fmt.Printf("NOT FINISHED: the damaged database could not be read to the end: %s\n", format.SafeLine(report.Unfinished))
	}
	if n := len(report.Mismatches); n > 0 {
		fmt.Printf("INTEGRITY FAILURE: %d nodes with hash mismatches:\n", n)
		printVerifyIDs(report.Mismatches)
		fmt.Println("Compare each one with a backup or the git history of .mtix/tasks.json first.")
		fmt.Println("Do not edit it to clear the mismatch: an edit stores a new hash over the changed text.")
	}
	if n := len(report.NoHash); n > 0 {
		fmt.Printf("NOT CHECKED: %d nodes without a stored content hash:\n", n)
		printVerifyIDs(report.NoHash)
	}
	if len(report.Mismatches)+len(report.NoHash) == 0 && report.Unfinished == "" {
		fmt.Println("All content hashes verified OK")
	}
	printVerifyUIDs(report)
	if report.ID == "" {
		fmt.Println("Content hashes of soft-deleted tasks are not checked.")
	}
}

// printVerifyUIDs writes the uid part of the report, and nothing when the uids
// could not be read (NOT FINISHED has said so).
func printVerifyUIDs(report *service.IntegrityReport) {
	switch {
	case report.UIDReport != "":
		fmt.Printf("INTEGRITY FAILURE: %s\n", report.UIDReport)
	case !report.UIDUniqueOK:
	case report.ID != "":
		fmt.Println("Its uid is not shared")
	default:
		fmt.Println("All node uids unique")
	}
}

// printVerifyIDs lists node ids, one on each line.
func printVerifyIDs(ids []string) {
	for _, id := range ids {
		fmt.Printf("  - %s\n", format.SafeLine(id))
	}
}
