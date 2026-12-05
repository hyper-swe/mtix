// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package lifecycle

import (
	"fmt"
	"sort"

	"github.com/hyper-swe/mtix/internal/relay/keyring"
	"github.com/hyper-swe/mtix/internal/relay/metadata"
)

// VerifyMode selects how much of the FR-21 section 6.5 handshake a
// record must pass before this peer may record it as its verified copy
// (MTIX-291.1, FR-21 5.6).
//
// The mode is chosen by the caller from a LOCAL fact, never from the
// outcome of an earlier check: a Full failure must not fall back to a
// weaker mode, or a writer of the shared medium could pick the anchor a
// peer pins.
type VerifyMode int

const (
	// VerifyFull checks the mode, a shared project whose first event hash
	// matches, and the current epoch key.
	VerifyFull VerifyMode = iota

	// VerifyJoiner checks the mode, that a local project prefix is one of
	// the record's projects, and the current epoch key. It is for a clone
	// joiner, whose bootstrap snapshot carries no first-event hash
	// (a trust-on-first-use window, MTIX-291.1 design section 6).
	VerifyJoiner

	// VerifyLocal checks only the mode and the current epoch key. It is
	// for `relay init`, whose record is built from this peer's own state.
	VerifyLocal
)

// VerifyRequest is what Verify checks a record against.
type VerifyRequest struct {
	// Doc is the record under test.
	Doc *metadata.Relay

	// KeysDir is this peer's epoch keyring directory.
	KeysDir string

	// Local is this peer's projects. Hashes are used by VerifyFull only.
	Local []metadata.Project

	// Authenticated is the mode this peer is configured for.
	Authenticated bool

	// Mode selects the checks.
	Mode VerifyMode
}

// Verify runs the handshake against an already-read record and reports
// what it agreed to. It is pure: no medium or local-state access beyond
// the keyring. Attach is metadata.Read followed by Verify(VerifyFull).
//
// No path may save a verified copy that has not passed Verify
// (FR-21 5.6, MTIX-291.1).
func Verify(req VerifyRequest) (*AttachResult, error) {
	doc := req.Doc
	if doc == nil {
		return nil, fmt.Errorf("verify relay record: %w", metadata.ErrRelayCorrupt)
	}
	if doc.Authenticated != req.Authenticated {
		return nil, fmt.Errorf("%w: relay is %s, this peer is configured %s",
			ErrModeMismatch, authWord(doc.Authenticated), authWord(req.Authenticated))
	}
	shared, err := verifyProjects(req)
	if err != nil {
		return nil, err
	}
	res := &AttachResult{Relay: doc, SharedProjects: shared}
	if !doc.Authenticated {
		return res, nil
	}
	epoch, ok := doc.CurrentKeyEpoch()
	if !ok {
		return nil, fmt.Errorf("%w: relay records no key epoch", metadata.ErrRelayCorrupt)
	}
	ring, err := keyring.Load(req.KeysDir)
	if err != nil {
		return nil, err
	}
	if _, err := ring.For(epoch); err != nil {
		return nil, err
	}
	res.KeyEpoch = epoch
	return res, nil
}

// verifyProjects applies the project check for the request's mode.
func verifyProjects(req VerifyRequest) ([]string, error) {
	switch req.Mode {
	case VerifyLocal:
		return nil, nil
	case VerifyJoiner:
		return joinerProjects(req.Doc.Projects, req.Local)
	default:
		return sharedProjects(req.Doc.Projects, req.Local)
	}
}

// joinerProjects intersects prefixes only; there is no anchor to compare.
func joinerProjects(relay, local []metadata.Project) ([]string, error) {
	have := make(map[string]bool, len(local))
	for _, p := range local {
		have[p.Prefix] = true
	}
	var shared []string
	for _, p := range relay {
		if have[p.Prefix] {
			shared = append(shared, p.Prefix)
		}
	}
	if len(shared) == 0 {
		return nil, ErrNoSharedProject
	}
	sort.Strings(shared)
	return shared, nil
}
