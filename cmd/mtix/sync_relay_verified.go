// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/hyper-swe/mtix/internal/relay/lifecycle"
	"github.com/hyper-swe/mtix/internal/relay/metadata"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/relay/tick"
	"github.com/hyper-swe/mtix/internal/sync/pushlock"
)

// The verified copy of relay.json (FR-21 5.6, MTIX-291.1): the peer's local
// record of the relay it attached to, kept so a damaged relay.json on the
// shared medium never stops data flow between attached peers.
const (
	// relayLocalSubdir is the peer's local relay directory under .mtix.
	relayLocalSubdir = "relay"

	// relayVerifiedLockName serializes every writer of the copy.
	relayVerifiedLockName = "relay-verified.lock"

	// relayLockRetryEvery and relayLockRetries bound an operator command's wait
	// for the lock: 100 ms steps for at most 2 s.
	relayLockRetryEvery = 100 * time.Millisecond
	relayLockRetries    = 20
)

// relayVerifiedDir is where the copy, its binding and meta-fallback.json live.
func relayVerifiedDir() string {
	return filepath.Join(app.mtixDir, relayLocalSubdir)
}

// canonicalRelayDir resolves sync.relay.dir to the one absolute, symlink-free
// path the copy is bound to. A relative setting is read against the project
// root (the parent of .mtix), never the working directory, so every command
// and the daemon agree (MTIX-291.1 M3).
func canonicalRelayDir(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("no relay directory configured")
	}
	if !filepath.IsAbs(dir) && app.mtixDir != "" {
		dir = filepath.Join(filepath.Dir(app.mtixDir), dir)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve relay dir %s: %w", dir, err)
	}
	root, err := segment.ResolveRoot(filepath.Clean(abs))
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("relay dir %s does not resolve", dir)
	}
	return root, nil
}

// withRelayVerifiedLock runs fn holding relay-verified.lock, waiting up to 2 s
// for another pass before it refuses with nothing changed.
func withRelayVerifiedLock(fn func() error) error {
	return withRelayVerifiedLockUsing(time.Sleep, fn)
}

// withRelayVerifiedLockUsing is withRelayVerifiedLock with the sleep injected.
func withRelayVerifiedLockUsing(sleep func(time.Duration), fn func() error) (err error) {
	var lock *pushlock.PushLock
	for attempt := 0; ; attempt++ {
		lock, err = pushlock.AcquireNamed(app.mtixDir, relayVerifiedLockName)
		if err == nil {
			break
		}
		if !errors.Is(err, pushlock.ErrLockHeld) {
			return fmt.Errorf("take the relay-verified lock: %w", err)
		}
		if attempt >= relayLockRetries {
			return errors.New("another relay pass is running; retry")
		}
		sleep(relayLockRetryEvery)
	}
	defer func() { err = errors.Join(err, lock.Release()) }()
	return fn()
}

// relayTickSaveLock takes the lock once for a tick's save; a held lock
// surfaces as pushlock.ErrLockHeld, which the pass skips.
func relayTickSaveLock() (func() error, error) {
	lock, err := pushlock.AcquireNamed(app.mtixDir, relayVerifiedLockName)
	if err != nil {
		return nil, err
	}
	return lock.Release, nil
}

// applyVerifiedCopyConfig fills the fields that make tick.Open keep and use the
// verified copy. readOnly (status, doctor) records nothing.
func applyVerifiedCopyConfig(ctx context.Context, cfg *tick.StackConfig, readOnly bool) {
	cfg.LocalDir = relayVerifiedDir()
	cfg.RequireAuth = relayRequireAuth()
	cfg.ReadOnly = readOnly
	cfg.Sleep = time.Sleep
	cfg.SaveLock = relayTickSaveLock
	cfg.LocalProjects = func() ([]metadata.Project, error) { return relayCloneLocalProjects(ctx) }
	cfg.CloneJoined = func() (string, bool, error) { return relayCloneJoinedFacts(ctx) }
}

// relayLocalProjects is this store's project with its history anchor.
func relayLocalProjects(ctx context.Context) ([]metadata.Project, error) {
	prefix, hash, err := app.store.GetOrComputeLocalFirstEventHash(ctx)
	if err != nil {
		return nil, fmt.Errorf("read local project history: %w", err)
	}
	if prefix == "" {
		return nil, nil
	}
	return []metadata.Project{{Prefix: prefix, FirstEventHash: hash}}, nil
}

// relayCloneJoinedFacts reads the two local facts that select Joiner mode: the
// clone-join marker's relay id and whether any clone-stamp row exists.
func relayCloneJoinedFacts(ctx context.Context) (marker string, stamped bool, err error) {
	if marker, err = app.store.RelayCloneJoined(ctx); err != nil {
		return "", false, err
	}
	if stamped, err = app.store.HasRelayCloneStamp(ctx); err != nil {
		return "", false, err
	}
	return marker, stamped, nil
}

// readStoredCopy returns this peer's verified copy, or nil when none is
// recorded or the stored one is unusable (it then reads as "no copy").
func readStoredCopy() (*metadata.Relay, error) {
	doc, _, err := metadata.ReadVerified(relayVerifiedDir())
	switch {
	case err == nil:
		return doc, nil
	case errors.Is(err, metadata.ErrVerifiedAbsent), errors.Is(err, metadata.ErrVerifiedUnusable):
		return nil, nil
	default:
		return nil, err
	}
}

// saveVerifiedCopy records doc as this peer's copy, bound to the canonical
// directory it was read from. Callers hold relay-verified.lock.
func saveVerifiedCopy(doc *metadata.Relay, dir string, mode metadata.SaveMode, savedBy string) error {
	canon, err := canonicalRelayDir(dir)
	if err == nil {
		_, err = os.Stat(canon)
	}
	if err != nil {
		return fmt.Errorf("relay dir %s does not resolve; not recording a verified copy: %w", dir, err)
	}
	return metadata.SaveVerified(relayVerifiedDir(), doc,
		metadata.Binding{RelayDir: canon, SavedBy: savedBy}, mode)
}

// copySaveMode picks the save mode for a copy after attach or init: create
// when none exists, replace otherwise (the same relay id acts as a successor).
func copySaveMode(prior *metadata.Relay) metadata.SaveMode {
	if prior == nil {
		return metadata.SaveCreate
	}
	return metadata.SaveReplace
}

// relayCloneLocalProjects is the joiner's project for the Joiner handshake: its
// first-event project when it has events, else the project prefix it was
// initialized with (an empty fresh store has no events yet). The hash is not
// compared in Joiner mode.
func relayCloneLocalProjects(ctx context.Context) ([]metadata.Project, error) {
	local, err := relayLocalProjects(ctx)
	if err != nil || len(local) > 0 {
		return local, err
	}
	if app.configSvc == nil {
		return nil, nil
	}
	prefix, getErr := app.configSvc.Get("prefix")
	if getErr != nil || prefix == "" {
		return nil, nil
	}
	return []metadata.Project{{Prefix: prefix}}, nil
}

// relayCloneGate is what `relay clone` import verifies before it writes.
type relayCloneGate struct {
	doc   *metadata.Relay
	prior *metadata.Relay
	prev  string // the clone-join marker before this import
}

// newRelayCloneGate reads the medium, runs the handshake in Joiner mode, and
// checks the stored copy before anything is written (FR-21 5.6, MTIX-291.1
// F2/F5/N7). Callers hold relay-verified.lock.
func newRelayCloneGate(ctx context.Context, dir string) (*relayCloneGate, error) {
	doc, err := metadata.Read(dir)
	if err != nil {
		return nil, fmt.Errorf("relay clone: %w\n  fix: %s", err, relayMetaFallbackRecovery)
	}
	local, err := relayCloneLocalProjects(ctx)
	if err != nil {
		return nil, err
	}
	if _, err = lifecycle.Verify(lifecycle.VerifyRequest{
		Doc: doc, KeysDir: relayKeysDir(), Local: local,
		Authenticated: relayRequireAuth(), Mode: lifecycle.VerifyJoiner,
	}); err != nil {
		return nil, relayAttachHint(err)
	}
	prior, err := readStoredCopy()
	if err != nil {
		return nil, err
	}
	if prior != nil {
		if prior.RelayID != doc.RelayID {
			return nil, fmt.Errorf("%w: this peer holds a verified copy of relay %s but relay.json here is relay %s; nothing was imported\n  fix: %s",
				metadata.ErrRelayCorrupt, prior.RelayID, doc.RelayID, relayMetaReinitRecovery)
		}
		if err = prior.CheckSuccessor(doc); err != nil {
			return nil, fmt.Errorf("%w\n  fix: %s", err, relayMetaFallbackRecovery)
		}
	}
	prev, err := app.store.RelayCloneJoined(ctx)
	if err != nil {
		return nil, err
	}
	if err = app.store.RecordRelayCloneJoined(ctx, doc.RelayID); err != nil {
		return nil, fmt.Errorf("relay clone: record the clone-join marker: %w", err)
	}
	return &relayCloneGate{doc: doc, prior: prior, prev: prev}, nil
}

// undo puts the clone-join marker back as it was, after an import that wrote
// no cursor (MTIX-291.1 M2).
func (g *relayCloneGate) undo(ctx context.Context) error {
	if g.prev == "" {
		return app.store.ClearRelayCloneJoined(ctx)
	}
	return app.store.RecordRelayCloneJoined(ctx, g.prev)
}

// finish rejoins this peer and records the copy once the import stands. A
// failure here is a warning: the import is done and a tick records the copy.
func (g *relayCloneGate) finish(dir, peer string, stderr io.Writer) {
	rec, err := lifecycle.RejoinPeer(dir, peer, g.prior)
	if err == nil {
		mode := metadata.SaveSuccessor
		if g.prior == nil {
			mode = metadata.SaveCreate
		}
		err = saveVerifiedCopy(rec, dir, mode, "clone")
	}
	if err != nil {
		fmt.Fprintf(stderr, "relay clone: the import stands; the verified copy is not recorded: %s\n  fix: %s\n",
			err, relayCloneRecordFix)
	}
}

// relayCloneRecordFix is the follow-up after a clone whose rejoin or copy save failed.
const relayCloneRecordFix = "run mtix sync relay tick once relay.json validates; it records the copy"
