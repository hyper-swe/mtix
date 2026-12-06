// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package metadata

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/hyper-swe/mtix/internal/relay/segment"
)

// Where a Resolution's record came from.
const (
	// SourceMedium is the record on the shared medium.
	SourceMedium = "medium"

	// SourceVerifiedCopy is this peer's local verified copy (FR-21 section 5.6).
	SourceVerifiedCopy = "verified_copy"
)

// CodeKeyAbsent mirrors keyring.CodeKeyAbsent for a fallback caused by a key the
// peer has not installed (keyring imports this package's neighbors, not it).
const CodeKeyAbsent = "RELAY_KEY_ABSENT"

// tornReadWait is the pause before the single re-read that absorbs a torn,
// non-atomic write by another host (MTIX-291.1 N12).
const tornReadWait = 250 * time.Millisecond

// ErrBoundElsewhere refuses a record read at a directory other than the one this
// peer's verified copy is bound to (table rows 5 and 7). It carries RELAY_META_CORRUPT.
var ErrBoundElsewhere = errors.New("the verified relay copy is bound to another directory")

// boundElsewhereError names both directories and, when known, both relay ids.
type boundElsewhereError struct{ detail string }

func (e *boundElsewhereError) Error() string {
	return CodeMetaCorrupt + ": " + ErrBoundElsewhere.Error() + ": " + e.detail
}

func (e *boundElsewhereError) Unwrap() []error { return []error{ErrBoundElsewhere, ErrRelayCorrupt} }

// ResolveRequest is what Resolve needs. RelayDir must be canonical (resolved).
type ResolveRequest struct {
	// RelayDir is the canonical relay root; LocalDir the peer's .mtix/relay.
	RelayDir string
	LocalDir string
	PeerID   string

	// KeyPresent reports whether this peer holds the key of an epoch.
	KeyPresent func(epoch uint16) bool

	// Sleep pauses before the torn-read re-read; nil skips the pause.
	Sleep func(time.Duration)
}

// Resolution is the record a pass runs from and why.
type Resolution struct {
	// Relay is the record to run from (the medium's, or the verified copy).
	Relay  *Relay
	Source string

	// Code explains a fallback ("" on the medium); MediumErr is the refused read.
	Code      string
	MediumErr error

	// Refresh: the medium is a legal successor that differs from the copy.
	// Rebind: the same relay at a new directory (table row 6).
	Refresh bool
	Rebind  bool

	// Medium is the record read (nil when refused); Copy, Binding and CopyErr
	// describe the local copy (CopyErr is ErrVerifiedAbsent or ErrVerifiedUnusable).
	Medium  *Relay
	Copy    *Relay
	Binding Binding
	CopyErr error
}

// Resolve decides which record a peer runs from, FR-21 section 5.6 (MTIX-291.1
// design section 4 table). A refusal returns the Resolution (for doctor) and
// the error; with no usable copy a refused medium is refused as before.
func Resolve(req ResolveRequest) (*Resolution, error) {
	res := &Resolution{}
	res.Copy, res.Binding, res.CopyErr = ReadVerified(req.LocalDir)
	have := res.CopyErr == nil
	res.Medium, res.MediumErr = Read(req.RelayDir)
	if res.MediumErr != nil && have && codeOfMedium(res.MediumErr) != CodeMetaAbsent &&
		codeOfMedium(res.MediumErr) != CodeMetaSymlink && req.Sleep != nil {
		req.Sleep(tornReadWait)
		res.Medium, res.MediumErr = Read(req.RelayDir)
	}
	switch {
	case !have && res.MediumErr != nil:
		return res, res.MediumErr
	case !have:
		res.Relay, res.Source = res.Medium, SourceMedium
		return res, nil
	case res.MediumErr != nil:
		return resolveRefusedMedium(req, res)
	}
	return resolveReadableMedium(req, res)
}

// codeOfMedium names the RELAY_* code of a medium read failure, or "".
func codeOfMedium(err error) string {
	if code := CodeOf(err); code != "" {
		return code
	}
	return segment.CodeOf(err)
}

func (res *Resolution) fallback(code string) (*Resolution, error) {
	res.Relay, res.Source, res.Code = res.Copy, SourceVerifiedCopy, code
	return res, nil
}

func (res *Resolution) bound(req ResolveRequest, detail string) error {
	return &boundElsewhereError{detail: fmt.Sprintf("this peer's copy is bound to %s, this read is %s; %s",
		res.Binding.RelayDir, req.RelayDir, detail)}
}

// resolveReadableMedium handles rows 1 to 6: the medium validates.
func resolveReadableMedium(req ResolveRequest, res *Resolution) (*Resolution, error) {
	atBound := req.RelayDir == res.Binding.RelayDir
	medium, copyDoc := res.Medium, res.Copy
	if medium.RelayID != copyDoc.RelayID {
		if !atBound {
			boundErr := res.bound(req, fmt.Sprintf("the relay here is %s, the copy is of %s", medium.RelayID, copyDoc.RelayID))
			return res, boundErr
		}
		res.MediumErr = &boundElsewhereError{detail: fmt.Sprintf("the medium holds relay %s, this peer's copy is of relay %s",
			medium.RelayID, copyDoc.RelayID)}
		return res.fallback(CodeMetaCorrupt)
	}
	succErr := copyDoc.CheckSuccessor(medium)
	switch {
	case succErr != nil && !atBound:
		boundErr := res.bound(req, succErr.Error())
		return res, boundErr
	case succErr != nil:
		res.MediumErr = succErr
		return res.fallback(CodeMetaCorrupt)
	case !atBound:
		res.Relay, res.Source, res.Rebind = medium, SourceMedium, true
		return res, nil
	}
	if keyMissing(req, copyDoc, medium) {
		return res.fallback(CodeKeyAbsent)
	}
	res.Relay, res.Source = medium, SourceMedium
	res.Refresh = !sameRecord(copyDoc, medium)
	return res, nil
}

// keyMissing is row 2: the medium adds an epoch whose key this peer lacks.
func keyMissing(req ResolveRequest, copyDoc, medium *Relay) bool {
	if !medium.Authenticated || req.KeyPresent == nil {
		return false
	}
	next, ok := medium.CurrentKeyEpoch()
	prev, _ := copyDoc.CurrentKeyEpoch()
	return ok && next > prev && !req.KeyPresent(next)
}

// resolveRefusedMedium handles rows 7 to 10: the medium is refused.
func resolveRefusedMedium(req ResolveRequest, res *Resolution) (*Resolution, error) {
	if req.RelayDir != res.Binding.RelayDir {
		boundErr := res.bound(req, "no fallback off the bound path: "+res.MediumErr.Error())
		return res, boundErr
	}
	code := codeOfMedium(res.MediumErr)
	switch code {
	case CodeMetaAbsent:
		if !peerSegmentsPresent(req.RelayDir, req.PeerID) {
			// Cannot be told from an unmounted medium: refuse, never read the copy.
			return res, res.MediumErr
		}
	case CodeMetaCorrupt, CodeMetaSymlink, segment.CodeMediumUnreadable:
	default:
		return res, res.MediumErr
	}
	return res.fallback(code)
}

// peerSegmentsPresent reports whether <root>/peers/<peer>/segments is a real
// directory, each component Lstat'd and nothing created (table row 10).
func peerSegmentsPresent(root, peer string) bool {
	dir := root
	for _, part := range []string{"peers", peer, "segments"} {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

// sameRecord compares two records by their canonical bytes.
func sameRecord(a, b *Relay) bool {
	x, errA := marshal(a)
	y, errB := marshal(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}
