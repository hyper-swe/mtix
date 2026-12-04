// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store"
)

// writeFileAtomic writes data to a temp file beside path and renames it over
// path, so a process re-reading the config (HistoryExport) never sees a
// truncated file. It keeps the mode of the file it replaces (0644 for a new
// one), writes through a symlink that stays inside the config directory (the
// link target is replaced, the link is kept) and refuses one that leaves it,
// and syncs the file and its directory before and after the rename.
func writeFileAtomic(path string, data []byte) error {
	return writeFileAtomicWithHooks(path, data, nil)
}

// configHooks are test seams for the config read and write paths. They are
// nil in production: no exported path takes one.
type configHooks struct {
	// beforeOpen runs once the config path is resolved, before the config
	// directory is opened.
	beforeOpen func()
	// afterOpen runs once the config directory is held open, before the first
	// read or write.
	afterOpen func()
	// stepErr, when set, is asked after each temp-file step of a write
	// succeeds (write, chmod, sync, close) and may return an error for it.
	stepErr func(step string) error
}

// after returns err, or, when err is nil, the error a test injected for step.
// It is a no-op on a nil receiver (production).
func (h *configHooks) after(step string, err error) error {
	if err != nil || h == nil || h.stepErr == nil {
		return err
	}
	return h.stepErr(step)
}

// writeFileAtomicWithHooks is writeFileAtomic with test seams (hooks is nil in
// production). Every step after the directory is opened goes through the held
// directory (os.Root), so open, temp create and rename stay in it.
func writeFileAtomicWithHooks(path string, data []byte, hooks *configHooks) (err error) {
	root, path, err := openConfigRoot(path, hooks)
	if err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	defer func() {
		if cerr := root.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("close config dir: %w", cerr)
		}
	}()
	if hooks != nil && hooks.afterOpen != nil {
		hooks.afterOpen()
	}
	return replaceInRoot(root, filepath.Base(path), data, hooks)
}

// openConfigRoot resolves the config path, opens its directory as a root and
// checks that the opened directory is the one the path checks resolved (same
// file identity). A mismatch is refused with a wrapped model.ErrInvalidInput
// and the root is closed. The caller closes the returned root.
func openConfigRoot(given string, hooks *configHooks) (*os.Root, string, error) {
	path, checked, err := store.ResolveConfigPathIdentity(given)
	if err != nil {
		return nil, "", fmt.Errorf("resolve path %s: %w", given, err)
	}
	if hooks != nil && hooks.beforeOpen != nil {
		hooks.beforeOpen()
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, "", fmt.Errorf("open config dir: %w", err)
	}
	opened, err := root.Stat(".")
	if err != nil {
		_ = root.Close()
		return nil, "", fmt.Errorf("stat config dir: %w", err)
	}
	if checked == nil || !os.SameFile(checked, opened) {
		_ = root.Close()
		return nil, "", fmt.Errorf("config directory is not the one that was checked: %w", model.ErrInvalidInput)
	}
	return root, path, nil
}

// replaceInRoot writes data to a temp file in root and renames it over base.
func replaceInRoot(root *os.Root, base string, data []byte, hooks *configHooks) error {
	mode := os.FileMode(0o644)
	if info, statErr := root.Stat(base); statErr == nil {
		mode = info.Mode().Perm()
	}
	tmp, name, err := createConfigTemp(root)
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	fail := func(step string, err error) error {
		_ = tmp.Close()
		_ = root.Remove(name)
		return fmt.Errorf("%s: %w", step, err)
	}
	steps := []struct {
		name string
		run  func() error
	}{
		{"write temp config", func() error { _, werr := tmp.Write(data); return werr }},
		{"chmod temp config", func() error { return tmp.Chmod(mode) }},
		{"sync temp config", tmp.Sync},
	}
	for _, s := range steps {
		if err := hooks.after(s.name, s.run()); err != nil {
			return fail(s.name, err)
		}
	}
	if err := hooks.after("close temp config", tmp.Close()); err != nil {
		_ = root.Remove(name)
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := root.Rename(name, base); err != nil {
		_ = root.Remove(name)
		return fmt.Errorf("replace config: %w", err)
	}
	return syncRoot(root)
}

// createConfigTemp creates a new, exclusive temp file inside root and returns
// it with its plain name in root (File.Name of a root file is a full path,
// which root operations refuse).
func createConfigTemp(root *os.Root) (*os.File, string, error) {
	for range 16 {
		var suffix [8]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			return nil, "", fmt.Errorf("temp name: %w", err)
		}
		name := ".config-" + hex.EncodeToString(suffix[:]) + ".tmp"
		f, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			return f, name, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, "", fmt.Errorf("open temp %s: %w", name, err)
		}
	}
	return nil, "", fmt.Errorf("no free temp name: %w", fs.ErrExist)
}

// syncRoot flushes the held directory's entry changes to disk.
func syncRoot(root *os.Root) error {
	d, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("open config dir: %w", err)
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return fmt.Errorf("sync config dir: %w", err)
	}
	if err := d.Close(); err != nil {
		return fmt.Errorf("close config dir: %w", err)
	}
	return nil
}

// readFileConfined resolves the config path, holds its directory open and
// reads the file through that held directory, so the read stays in it. hooks
// is a test seam (nil in production). Every failure is wrapped with context
// and keeps its cause in the chain (resolve failures, a directory that is not
// the one that was checked, close errors). A missing file, a missing directory
// and an entry that resolves to nothing all keep fs.ErrNotExist in the chain.
func readFileConfined(given string, hooks *configHooks) (data []byte, err error) {
	root, path, err := openConfigRoot(given, hooks)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	defer func() {
		if cerr := root.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("close config dir: %w", cerr)
		}
	}()
	if hooks != nil && hooks.afterOpen != nil {
		hooks.afterOpen()
	}
	f, err := root.Open(filepath.Base(path))
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, entryOpenError(root, path, err))
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("close config %s: %w", path, cerr)
		}
	}()
	if err = checkEntryIdentity(root, filepath.Base(path), f); err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	data, err = io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	return data, nil
}

// checkEntryIdentity refuses a read when the opened file and the directory
// entry differ in identity; it wraps model.ErrInvalidInput.
func checkEntryIdentity(root *os.Root, base string, f *os.File) error {
	opened, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat config: %w", err)
	}
	entry, err := root.Lstat(base)
	if err != nil {
		return fmt.Errorf("stat config entry: %w", err)
	}
	if !os.SameFile(opened, entry) {
		return fmt.Errorf("config entry does not match: %w", model.ErrInvalidInput)
	}
	return nil
}

// entryOpenError classifies a failed open of the config entry. An entry that is
// a link whose target does not exist (the held directory refuses to follow it
// out, so the open error is not a not-exist error) resolves to nothing: it is
// reported as fs.ErrNotExist, the same as a missing file, so load treats it as
// no file and a write replaces the entry. Any other failure is returned as is.
func entryOpenError(root *os.Root, path string, openErr error) error {
	if errors.Is(openErr, fs.ErrNotExist) {
		return openErr
	}
	info, err := root.Lstat(filepath.Base(path))
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return openErr
	}
	// Read-only classification of the error; no data is read through this path.
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("config entry resolves to nothing: %w", fs.ErrNotExist)
	}
	return openErr
}

// syncDir flushes a directory entry change to disk.
func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // dir is the config file's own directory
	if err != nil {
		return fmt.Errorf("open config dir: %w", err)
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return fmt.Errorf("sync config dir: %w", err)
	}
	if err := d.Close(); err != nil {
		return fmt.Errorf("close config dir: %w", err)
	}
	return nil
}

// parseDuration parses a duration string with support for "d" (days) suffix.
func parseDuration(s string, fallback time.Duration) time.Duration {
	if s == "" {
		return fallback
	}
	// Handle "30d" format.
	if strings.HasSuffix(s, "d") {
		s = strings.TrimSuffix(s, "d")
		days := 0
		for _, c := range s {
			if c < '0' || c > '9' {
				return fallback
			}
			days = days*10 + int(c-'0')
		}
		return time.Duration(days) * 24 * time.Hour
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return fallback
	}
	return d
}
