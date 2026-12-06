// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
	"time"

	"github.com/hyper-swe/mtix/internal/relay/keyring"
	"github.com/hyper-swe/mtix/internal/relay/metadata"
	"github.com/hyper-swe/mtix/internal/relay/tick"
)

// relayKeyAbsentFallbackFix is the fix when the medium adds a key epoch this
// peer has not installed.
const relayKeyAbsentFallbackFix = "copy the new key epoch into the relay keys directory out of band (mode 0600) " +
	"and run mtix sync relay tick; this peer keeps publishing under its current epoch until then"

// relayMetaFallbackFix names the fix for a fallback code.
func relayMetaFallbackFix(code string) string {
	if code == "RELAY_KEY_ABSENT" {
		return relayKeyAbsentFallbackFix
	}
	return relayMetaFallbackRecovery
}

// resolveRelayRecord decides which relay record a read-only command shows: the
// medium's, or this peer's verified copy while the medium is refused. It writes
// nothing.
func resolveRelayRecord(dir, self string) (*metadata.Resolution, error) {
	return metadata.Resolve(metadata.ResolveRequest{
		RelayDir: dir, LocalDir: relayVerifiedDir(), PeerID: self,
		KeyPresent: func(epoch uint16) bool {
			ring, err := keyring.Load(relayKeysDir())
			if err != nil {
				return false
			}
			_, err = ring.For(epoch)
			return err == nil
		},
		Sleep: time.Sleep,
	})
}

// relayMetaFailureOf describes a fallback for status and doctor, or nil when
// the record came from the medium. It prefers the pass counters tick recorded.
func relayMetaFailureOf(res *metadata.Resolution) *relayMetaFailure {
	if res == nil || res.Source != metadata.SourceVerifiedCopy {
		return nil
	}
	reason := "the relay record was not used"
	if res.MediumErr != nil {
		reason = res.MediumErr.Error()
	}
	if saved, err := tick.ReadMetaFallback(relayVerifiedDir()); err == nil && saved != nil && saved.Code == res.Code {
		return &relayMetaFailure{Code: saved.Code, Reason: saved.Reason, Passes: saved.Passes,
			FirstAt: saved.FirstAt, LastAt: saved.LastAt}
	}
	return &relayMetaFailure{Code: res.Code, Reason: reason}
}

// printRelayMetaFallback says, once per pass, that this peer is moving data
// from its verified copy because the medium's relay.json was refused
// (FR-21 5.6, MTIX-291.1). It prints nothing on a healthy medium.
func printRelayMetaFallback(w io.Writer, stack *tick.Stack) {
	fb := stack.MetaFallback
	if fb == nil {
		return
	}
	fmt.Fprintf(w, "%s: relay.json refused (%s); moving data from this peer's verified copy\n  fix: %s\n",
		fb.Code, oneLine(fb.Reason), relayMetaFallbackFix(fb.Code))
}
