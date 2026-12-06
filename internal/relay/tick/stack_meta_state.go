// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package tick

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// MetaFallbackFile is the local record of a pass that ran from the verified
// copy because the medium's relay.json was refused (MTIX-291.1, FR-21 5.6).
const MetaFallbackFile = "meta-fallback.json"

// metaFallbackEvery bounds how often an unchanged fallback rewrites its file
// (MTIX-291.1 F14): one write per minute, not one per pass.
const metaFallbackEvery = 60 * time.Second

// MetaFallback describes how long and why this peer has run from its verified
// copy. Passes counts the passes that wrote the record, so it is a floor.
type MetaFallback struct {
	Code    string    `json:"code"`
	Reason  string    `json:"reason"`
	Passes  int       `json:"passes"`
	FirstAt time.Time `json:"first_at"`
	LastAt  time.Time `json:"last_at"`
}

// ReadMetaFallback loads localDir/meta-fallback.json. It returns nil with a nil
// error when the file does not exist; an unreadable or corrupt file is an error.
func ReadMetaFallback(localDir string) (*MetaFallback, error) {
	body, err := os.ReadFile(filepath.Join(localDir, MetaFallbackFile)) // #nosec G304 -- fixed name under the local relay dir
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", MetaFallbackFile, err)
	}
	var fb MetaFallback
	if err := json.Unmarshal(body, &fb); err != nil {
		return nil, fmt.Errorf("parse %s: %w", MetaFallbackFile, err)
	}
	return &fb, nil
}

// writeMetaFallback writes the record atomically with mode 0600.
func writeMetaFallback(localDir string, fb *MetaFallback) error {
	body, err := json.MarshalIndent(fb, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", MetaFallbackFile, err)
	}
	if err = os.MkdirAll(localDir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", localDir, err)
	}
	tmp, err := os.CreateTemp(localDir, MetaFallbackFile+".*")
	if err != nil {
		return fmt.Errorf("create temp %s: %w", MetaFallbackFile, err)
	}
	name := tmp.Name()
	if err := errors.Join(tmp.Chmod(0o600), writeAll(tmp, append(body, '\n'))); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", name, err)
	}
	if err := os.Rename(name, filepath.Join(localDir, MetaFallbackFile)); err != nil {
		return fmt.Errorf("rename %s: %w", name, err)
	}
	return nil
}

func writeAll(f *os.File, body []byte) error {
	if _, err := f.Write(body); err != nil {
		return fmt.Errorf("write %s: %w", f.Name(), err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", f.Name(), err)
	}
	return nil
}

// advanceMetaFallback computes the record for this pass from the previous one
// and reports whether it must be written now (entry, change, or the minute is up).
func advanceMetaFallback(prev *MetaFallback, code, reason string, now time.Time) (fb *MetaFallback, write bool) {
	if prev == nil || prev.Code != code || prev.Reason != reason {
		return &MetaFallback{Code: code, Reason: reason, Passes: 1, FirstAt: now, LastAt: now}, true
	}
	if now.Sub(prev.LastAt) < metaFallbackEvery {
		return prev, false
	}
	return &MetaFallback{Code: code, Reason: reason, Passes: prev.Passes + 1, FirstAt: prev.FirstAt, LastAt: now}, true
}

// clearMetaFallback removes the record once the medium validates again.
func clearMetaFallback(localDir string) error {
	err := os.Remove(filepath.Join(localDir, MetaFallbackFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clear %s: %w", MetaFallbackFile, err)
	}
	return nil
}
