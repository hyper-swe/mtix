// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package tick

import (
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/hyper-swe/mtix/internal/relay/keyring"
	"github.com/hyper-swe/mtix/internal/relay/lifecycle"
	"github.com/hyper-swe/mtix/internal/relay/metadata"
	"github.com/hyper-swe/mtix/internal/sync/pushlock"
)

// metaOutcome is the record a pass runs from and where it came from.
type metaOutcome struct {
	doc      *metadata.Relay
	source   string
	fallback *MetaFallback
}

// resolveMeta decides which relay record this pass runs from (FR-21 5.6,
// MTIX-291.1 design section 4). Without LocalDir the stack reads the medium as
// before this change; with it, the verified copy backs a refused medium, the
// mode is checked on whichever record is used, and the copy is kept current.
func resolveMeta(cfg *StackConfig, log *slog.Logger) (*metaOutcome, error) {
	if cfg.LocalDir == "" {
		doc, err := metadata.Read(cfg.RelayDir)
		if err != nil {
			return nil, err
		}
		return &metaOutcome{doc: doc, source: metadata.SourceMedium}, nil
	}
	if cfg.Now == nil {
		return nil, errors.New("relay stack: Now is required when LocalDir is set")
	}
	sleep := cfg.Sleep
	if sleep == nil {
		sleep = time.Sleep
	}
	res, err := metadata.Resolve(metadata.ResolveRequest{
		RelayDir: cfg.RelayDir, LocalDir: cfg.LocalDir, PeerID: cfg.PeerID,
		KeyPresent: keyPresent(cfg.KeysDir), Sleep: sleep,
	})
	if err != nil {
		return nil, err
	}
	if res.Relay.Authenticated != cfg.RequireAuth {
		return nil, fmt.Errorf("%w: relay is %s, this peer is configured %s",
			lifecycle.ErrModeMismatch, authWord(res.Relay.Authenticated), authWord(cfg.RequireAuth))
	}
	out := &metaOutcome{doc: res.Relay, source: res.Source}
	if res.Source == metadata.SourceVerifiedCopy {
		out.fallback = noteFallback(cfg, log, res)
		return out, nil
	}
	if !cfg.ReadOnly {
		if err := clearMetaFallback(cfg.LocalDir); err != nil {
			log.Warn("relay metadata fallback record not cleared", "error", err)
		}
		maintainCopy(cfg, log, res)
	}
	return out, nil
}

func authWord(authenticated bool) string {
	if authenticated {
		return "authenticated"
	}
	return "unauthenticated"
}

// keyPresent reports whether the local keyring holds an epoch's key.
func keyPresent(keysDir string) func(uint16) bool {
	return func(epoch uint16) bool {
		ring, err := keyring.Load(keysDir)
		if err != nil {
			return false
		}
		_, err = ring.For(epoch)
		return err == nil
	}
}

// fallbackReason names why the medium was not used.
func fallbackReason(res *metadata.Resolution) string {
	if res.MediumErr != nil {
		return res.MediumErr.Error()
	}
	if res.Medium != nil {
		if next, ok := res.Medium.CurrentKeyEpoch(); ok {
			return fmt.Sprintf("the relay record adds key epoch %d and its key is not installed on this peer", next)
		}
	}
	return "the relay record was not used"
}

// noteFallback logs the fallback loudly and keeps meta-fallback.json current.
func noteFallback(cfg *StackConfig, log *slog.Logger, res *metadata.Resolution) *MetaFallback {
	reason := fallbackReason(res)
	epoch, _ := res.Relay.CurrentKeyEpoch()
	log.Error("relay metadata fallback", "code", res.Code, "reason", reason,
		"source", metadata.SourceVerifiedCopy, "key_epoch", epoch)
	prev, readErr := ReadMetaFallback(cfg.LocalDir)
	if readErr != nil {
		log.Warn("relay metadata fallback record unreadable", "error", readErr)
		prev = nil
	}
	fb, write := advanceMetaFallback(prev, res.Code, reason, cfg.Now())
	if write && !cfg.ReadOnly {
		if err := writeMetaFallback(cfg.LocalDir, fb); err != nil {
			log.Warn("relay metadata fallback record not written", "error", err)
		}
	}
	return fb
}

// maintainCopy applies refresh (Q1), rebind (row 6) and migration (Q2) when the
// medium validated. A failure records nothing and never stops the pass.
func maintainCopy(cfg *StackConfig, log *slog.Logger, res *metadata.Resolution) {
	var (
		mode metadata.SaveMode
		verr error
	)
	switch {
	case res.Rebind:
		mode, verr = metadata.SaveSuccessor, verifyForCopy(cfg, res.Medium)
	case res.Refresh:
		mode = metadata.SaveSuccessor
	case res.Copy == nil:
		mode, verr = metadata.SaveCreate, verifyForCopy(cfg, res.Medium)
	default:
		return
	}
	if verr != nil {
		log.Warn("relay verified copy not recorded: the handshake failed", "error", verr)
		return
	}
	err := saveCopy(cfg, res.Medium, mode)
	if mode == metadata.SaveCreate && errors.Is(err, metadata.ErrVerifiedExists) {
		err = saveCopy(cfg, res.Medium, metadata.SaveSuccessor)
	}
	switch {
	case err == nil, errors.Is(err, metadata.ErrNotSuccessor), errors.Is(err, pushlock.ErrLockHeld):
		// Saved, or a stale read or a concurrent writer: the next pass re-reads (N8).
	default:
		log.Warn("relay verified copy not updated", "error", err)
	}
}

// verifyForCopy runs the handshake in the mode a LOCAL fact selects. A failed
// Full check never falls back to Joiner (MTIX-291.1 N1).
func verifyForCopy(cfg *StackConfig, doc *metadata.Relay) error {
	mode := lifecycle.VerifyFull
	if cfg.CloneJoined != nil {
		marker, stamped, err := cfg.CloneJoined()
		if err != nil {
			return fmt.Errorf("read clone-join fact: %w", err)
		}
		if marker == doc.RelayID || (marker == "" && stamped) {
			mode = lifecycle.VerifyJoiner
		}
	}
	var local []metadata.Project
	if cfg.LocalProjects != nil {
		var err error
		if local, err = cfg.LocalProjects(); err != nil {
			return fmt.Errorf("read local projects: %w", err)
		}
	}
	_, err := lifecycle.Verify(lifecycle.VerifyRequest{
		Doc: doc, KeysDir: cfg.KeysDir, Local: local, Authenticated: cfg.RequireAuth, Mode: mode,
	})
	return err
}

// saveCopy records doc under relay-verified.lock (when injected).
func saveCopy(cfg *StackConfig, doc *metadata.Relay, mode metadata.SaveMode) (err error) {
	if cfg.SaveLock != nil {
		release, lockErr := cfg.SaveLock()
		if lockErr != nil {
			return lockErr
		}
		defer func() { err = errors.Join(err, release()) }()
	}
	return metadata.SaveVerified(cfg.LocalDir, doc,
		metadata.Binding{RelayDir: cfg.RelayDir, SavedBy: "tick"}, mode)
}
