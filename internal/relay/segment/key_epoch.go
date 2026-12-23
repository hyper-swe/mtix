// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package segment

import (
	"errors"
	"fmt"
)

// A key rotation leaves this peer's older segments under the older key
// (FR-21 §8.2), so every read of its own stream selects the key by the epoch
// in the segment header (MTIX-64.26).

// epochKeyError reports a segment whose key epoch has no key here. It carries
// the header, which is readable without a key.
type epochKeyError struct {
	header Header
	err    error
}

func (e *epochKeyError) Error() string {
	return fmt.Sprintf("key epoch %d of segment %d: %v", e.header.KeyEpoch, e.header.SegmentNo, e.err)
}

func (e *epochKeyError) Unwrap() error { return e.err }

// keyOf returns the key h's records are verified with.
func (o ScanOptions) keyOf(h Header) ([]byte, error) {
	if o.KeyFor == nil {
		return o.Key, nil
	}
	if !h.Authenticated() {
		return nil, fmt.Errorf("%w: segment is unauthenticated but the relay has keys", ErrUnauthenticatedKey)
	}
	key, err := o.KeyFor(h.KeyEpoch)
	if err != nil {
		return nil, &epochKeyError{header: h, err: err}
	}
	return key, nil
}

// ScanOptions returns the options for reading this peer's own segments:
// each one with the key of the epoch it was written under.
func (c WriterConfig) ScanOptions() ScanOptions {
	opts := ScanOptions{ExpectPeerID: c.PeerID}
	if !c.Unauthenticated {
		opts.KeyFor = c.keyFor
	}
	return opts
}

// keyFor returns the key for one of this peer's own key epochs.
func (c WriterConfig) keyFor(epoch uint16) ([]byte, error) {
	if epoch == c.KeyEpoch {
		return c.Key, nil
	}
	if c.KeyFor == nil {
		return nil, fmt.Errorf("only the key of epoch %d was supplied", c.KeyEpoch)
	}
	key, err := c.KeyFor(epoch)
	if err != nil {
		return nil, fmt.Errorf("%w; this peer's own segments need it: "+
			"install the key file of epoch %d in .mtix/relay/keys/ (mode 0600), copied from another peer, "+
			"then run `mtix sync relay tick`; only if that key is lost on every peer, run `mtix sync relay reset-peer`",
			err, epoch)
	}
	return key, nil
}

// startsNewPubEpochWithoutOldKey reports whether scanErr, the verdict on the
// newest segment, is only a missing key in front of a newer publisher epoch.
// The new epoch starts at the base the operator declared, so the end of the
// old one is not needed: reset-peer stays the way out when the old key is
// lost for good. A segment of an epoch newer than the store's is refused.
func startsNewPubEpochWithoutOldKey(cfg WriterConfig, scanErr error) bool {
	var noKey *epochKeyError
	return errors.As(scanErr, &noKey) && noKey.header.PubEpoch < cfg.PubEpoch && cfg.NextRS != 0
}
