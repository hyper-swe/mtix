// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// boardEnrolGuardError distinguishes enrolment recovery from an operator-state
// or adapter failure while retaining the original error chain.
type boardEnrolGuardError struct{ cause error }

// Error reports the enrolment guard's cause with board context.
func (e *boardEnrolGuardError) Error() string { return "board enrolment guard: " + e.cause.Error() }

// Unwrap preserves the original enrolment sentinel and filesystem error.
func (e *boardEnrolGuardError) Unwrap() error { return e.cause }

func checkBoardEnrolGuard(root string) error {
	if err := service.CheckEnrolGuard(filepath.Join(root, ".mtix"), false); err != nil {
		return &boardEnrolGuardError{cause: err}
	}
	return nil
}

// openEnrolGuardedStore is the existing-store opener shared by initApp-bypassing
// writers (FR-20.4, MTIX-112.17.16.21). This checks, rather than holds, enrolment.
// A later move may still overlap the operation; an explicit database filename
// prevents a missing data directory from becoming a regular SQLite file.
func openEnrolGuardedStore(root string, logger *slog.Logger) (*sqlite.Store, error) {
	if err := checkBoardEnrolGuard(root); err != nil {
		return nil, err
	}
	data := filepath.Join(root, ".mtix", "data")
	info, err := os.Stat(data)
	if err != nil {
		return nil, fmt.Errorf("the board at %s has no data directory: %w", filepath.Join(root, ".mtix"), err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("the board data path is not a directory: %w", model.ErrInvalidInput)
	}
	return openProjectStore(filepath.Join(data, "mtix.db"), filepath.Join(root, ".mtix"), logger)
}

// openProjectStore keeps the transport configuration tied to its project even
// when enrolment opens a scratch clone or a moved data directory. dbPath is
// passed to the store unchanged, exactly as sqlite.New took it before: a data
// directory resolves to its mtix.db, and a path that does not exist yet is
// created as given (the worktree enrolment seeds its clone that way).
func openProjectStore(dbPath, mtixDir string, logger *slog.Logger) (*sqlite.Store, error) {
	return sqlite.NewWithDecisionTransports(dbPath, logger, decisionTransports(mtixDir))
}

// onlyDiagnoses reports whether cmd must leave the board as it is: mtix doctor
// and mtix sync doctor open without repairing a stale decision index. mtix
// doctor reports the stale index and names the repair.
func onlyDiagnoses(cmd *cobra.Command) bool {
	return cmd.Name() == "doctor"
}

// openProjectStoreForInspection opens a store that enrolment reads before it
// decides: the open repairs no decision index, so that a refused enrolment
// leaves the store as it was (MTIX-219). A write through it still indexes.
func openProjectStoreForInspection(dbPath, mtixDir string, logger *slog.Logger) (*sqlite.Store, error) {
	return sqlite.NewForDiagnosis(dbPath, logger, decisionTransports(mtixDir))
}
