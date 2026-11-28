// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/model"
)

func newDispatcherUnlistCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "unlist <absolute-checkout-path>",
		Short: "Remove a checkout listing and its enrollment from this host",
		Long:  "Use the physical checkout path printed by doctor. After unlisting, register an agent from a host shell in the checkout to list a trusted replacement store for local scanning. Unlist records an unlist audit entry that earlier builds do not read, so after an unlist the host registry is not readable by an older mtix (forward-only: do not roll back the binary after using it). A repeat unlist of the same path reports not found and is safe to ignore.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				return fmt.Errorf("unlisting removes this checkout's host listing and enrollment; confirm with --yes: %w", model.ErrInvalidInput)
			}
			if !filepath.IsAbs(args[0]) || filepath.Clean(args[0]) != args[0] {
				return fmt.Errorf("use the clean absolute checkout path printed by doctor: %w", model.ErrInvalidInput)
			}
			state, err := operatorState()
			if err != nil {
				return fmt.Errorf("resolve host registry for unlist: %w", err)
			}
			if err := state.UnlistCheckout(cmd.Context(), args[0], utcNow()); err != nil {
				return fmt.Errorf("unlist checkout %q: %w", args[0], err)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "Confirm removal of the named checkout's listing and enrollment")
	return cmd
}
