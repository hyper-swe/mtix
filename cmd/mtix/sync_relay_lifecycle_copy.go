// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/relay/lifecycle"
	"github.com/hyper-swe/mtix/internal/relay/metadata"
)

// The operator lifecycle commands keep the verified copy of relay.json current
// (FR-21 5.6, MTIX-291.1). Each runs under relay-verified.lock from before it
// reads the medium until after it saves, and none saves a record that has not
// passed lifecycle.Verify.

// cwdAbs makes a directory argument absolute against the working directory,
// where the operator typed it.
func cwdAbs(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	return abs
}

// initWithCopy creates the relay and records the copy. The stored copy is read
// before the medium is written (N3); a save failure afterwards is a warning,
// because re-running init would hit ErrRelayExists (N6).
func initWithCopy(cmd *cobra.Command, req lifecycle.InitRequest) (*lifecycle.InitResult, error) {
	var res *lifecycle.InitResult
	err := withRelayVerifiedLock(func() error {
		prior, err := readStoredCopy()
		if err != nil {
			return err
		}
		if res, err = lifecycle.Init(req); err != nil {
			return err
		}
		recordInitCopy(cmd.ErrOrStderr(), req, res, prior)
		return nil
	})
	return res, err
}

func recordInitCopy(w io.Writer, req lifecycle.InitRequest, res *lifecycle.InitResult, prior *metadata.Relay) {
	_, err := lifecycle.Verify(lifecycle.VerifyRequest{
		Doc: res.Relay, KeysDir: req.KeysDir, Authenticated: req.Authenticated, Mode: lifecycle.VerifyLocal,
	})
	if err == nil {
		if prior != nil && prior.RelayID != res.Relay.RelayID {
			fmt.Fprintf(w, "this peer's verified copy of relay %s is replaced by relay %s\n", prior.RelayID, res.Relay.RelayID)
		}
		err = saveVerifiedCopy(res.Relay, cwdAbs(req.RelayDir), copySaveMode(prior), "init")
	}
	if err != nil {
		fmt.Fprintf(w, "relay %s created; verified copy not recorded: %s\n  fix: %s\n",
			res.Relay.RelayID, err, relayCloneRecordFix)
	}
}

// attachWithCopy runs the handshake and records the copy. Attaching to the same
// relay saves only a legal successor of the stored copy; another relay replaces it.
func attachWithCopy(cmd *cobra.Command, req lifecycle.AttachRequest) (*lifecycle.AttachResult, error) {
	var res *lifecycle.AttachResult
	err := withRelayVerifiedLock(func() error {
		var err error
		if res, err = lifecycle.Attach(req); err != nil {
			return relayAttachHint(err)
		}
		prior, err := readStoredCopy()
		if err != nil {
			return err
		}
		if prior != nil && prior.RelayID != res.Relay.RelayID {
			fmt.Fprintf(cmd.ErrOrStderr(), "replacing this peer's verified copy of relay %s with relay %s\n",
				prior.RelayID, res.Relay.RelayID)
		}
		if err = saveVerifiedCopy(res.Relay, cwdAbs(req.RelayDir), copySaveMode(prior), "attach"); err != nil {
			return copySaveFix(err)
		}
		return nil
	})
	return res, err
}

// copySaveFix adds the recovery to a refused copy save.
func copySaveFix(err error) error {
	if errors.Is(err, metadata.ErrNotSuccessor) {
		return fmt.Errorf("%w\n  fix: %s", err, relayMetaWrongCopyRecovery)
	}
	return err
}

// rotateWithCopy rotates the key and saves the successor. The pre-check runs
// before any key is installed; a save failure after the medium was rewritten is
// a warning that says not to re-run (N6).
func rotateWithCopy(cmd *cobra.Command, dir string, req lifecycle.RotateRequest) (*lifecycle.RotateResult, error) {
	var res *lifecycle.RotateResult
	err := withRelayVerifiedLock(func() error {
		prior, err := readStoredCopy()
		if err != nil {
			return err
		}
		req.Prior = prior
		if res, err = lifecycle.RotateKey(req); err != nil {
			return copySaveFix(err)
		}
		if prior == nil {
			return nil
		}
		if saveErr := saveVerifiedCopy(res.Relay, dir, metadata.SaveSuccessor, "rotate-key"); saveErr != nil {
			fmt.Fprintf(cmd.ErrOrStderr(),
				"key epoch %d recorded on the medium; verified copy not updated: %s; the next mtix sync relay tick records it. Do not re-run rotate-key.\n",
				res.KeyEpoch, saveErr)
		}
		return nil
	})
	return res, err
}

// retireWithCopy retires a peer and saves the resulting record when this peer
// holds a copy; a peer with none records nothing (no handshake ran).
func retireWithCopy(cmd *cobra.Command, dir, peerID string) error {
	return withRelayVerifiedLock(func() error {
		prior, err := readStoredCopy()
		if err != nil {
			return err
		}
		rec, err := lifecycle.RetirePeer(dir, peerID, prior)
		if err != nil {
			return copySaveFix(err)
		}
		if prior == nil {
			return nil
		}
		if saveErr := saveVerifiedCopy(rec, dir, metadata.SaveSuccessor, "retire-peer"); saveErr != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "%s retired; verified copy not updated: %s\n  fix: %s\n",
				peerID, saveErr, relayCloneRecordFix)
		}
		return nil
	})
}
