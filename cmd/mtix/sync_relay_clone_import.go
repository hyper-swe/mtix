// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/relay/bootstrap"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// importRelaySnapshot imports one snapshot after the copy gate has verified
// the medium and the stored copy (FR-21 5.6, MTIX-291.1). The caller holds
// relay-verified.lock and has run the synced-store guard.
//
// The clone-join marker is written before the import and put back when the
// import fails before any cursor was seeded (M2), so a marker never outlives
// a clone that imported nothing.
func importRelaySnapshot(ctx context.Context, cmd *cobra.Command, dir, path string, f importFlags) error {
	gate, err := newRelayCloneGate(ctx, dir)
	if err != nil {
		return err
	}
	opts := sqlite.ImportReconcileOptions{Mode: sqlite.ImportModeMerge, Workflow: workflowResolution(f),
		HoldPush: holdPushForAdoption} // MTIX-95.31.16: an adopted uid moves pending events under the push lock
	res, err := bootstrap.ImportSnapshot(ctx, bootstrap.ImportRequest{Store: app.store, Path: path, Options: opts})
	if res.Report != nil {
		fmt.Fprint(cmd.ErrOrStderr(), res.Report.String())
	}
	if err != nil {
		if undoErr := gate.undo(ctx); undoErr != nil {
			return errors.Join(err, fmt.Errorf("restore the clone-join marker: %w", undoErr))
		}
		return err
	}
	// The cursor is seeded as it always was (epoch 0, so the store advances it
	// on the first poll) with the stamped epoch beside it, atomically; the stamp
	// feeds the continuity check only (MTIX-265).
	if seedErr := bootstrap.SeedCloneCursors(ctx, app.store, res); seedErr != nil {
		return seedErr
	}
	if peer, peerErr := relayPeerID(); peerErr == nil {
		// Rejoining clears any retirement, so this peer counts in the prune
		// quorum again (§6.7); the resulting record becomes the verified copy.
		gate.finish(dir, peer, cmd.ErrOrStderr())
	}
	fmt.Fprintf(cmd.OutOrStdout(), "imported %d node(s); tailing from the stamped positions\n", res.NodesImported)
	return nil
}
