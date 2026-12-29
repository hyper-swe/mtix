// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package metadata

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// VerifiedCopyName is the peer's verified copy of relay.json, kept in its own
// local configuration (FR-21 section 5.6, MTIX-291.1). It is a valid relay.json
// and a restore source.
const VerifiedCopyName = "relay.verified.json"

// VerifiedBindingName names the binding that ties the copy to one relay and one
// canonical relay directory.
const VerifiedBindingName = "relay.verified.bind.json"

const (
	verifiedDirMode  os.FileMode = 0o700
	verifiedFileMode os.FileMode = 0o600
)

// SaveMode says what SaveVerified may replace. The rule is enforced inside
// SaveVerified, never by its caller (MTIX-291.1 N5).
type SaveMode int

const (
	// SaveCreate writes only when no usable copy exists.
	SaveCreate SaveMode = iota + 1

	// SaveSuccessor replaces only a legal successor of the stored copy, and
	// is a no-op for an equal record and binding.
	SaveSuccessor

	// SaveReplace replaces a copy of ANOTHER relay_id (attach, init); the
	// same relay_id behaves as SaveSuccessor.
	SaveReplace
)

// Verified-copy refusals. Callers dispatch with errors.Is.
var (
	// ErrVerifiedAbsent means this peer has recorded no copy.
	ErrVerifiedAbsent = errors.New("no verified relay copy recorded on this peer")

	// ErrVerifiedExists refuses SaveCreate over a usable copy.
	ErrVerifiedExists = errors.New("a verified relay copy already exists")

	// ErrVerifiedUnusable means a copy or its binding is present but cannot be
	// trusted: it travels inside RELAY_META_CORRUPT and reads as "no usable
	// copy" (fail closed).
	ErrVerifiedUnusable = errors.New("this peer's verified relay copy is unusable")

	// ErrNotSuccessor marks a record that is not a legal successor of the one it
	// would replace. It always travels inside RELAY_META_CORRUPT.
	ErrNotSuccessor = errors.New("relay record is not an extension of the verified copy")
)

// notSuccessorError carries the immutable-field cause behind ErrNotSuccessor.
type notSuccessorError struct{ cause error }

func (e *notSuccessorError) Error() string {
	return CodeMetaCorrupt + ": not an extension of this peer's verified copy: " + e.cause.Error()
}

func (e *notSuccessorError) Unwrap() []error {
	return []error{ErrNotSuccessor, ErrRelayCorrupt, e.cause}
}

// unusableError names why a local copy cannot be used, with the local path.
type unusableError struct{ detail string }

func (e *unusableError) Error() string {
	return CodeMetaCorrupt + ": this peer's verified relay copy is unusable: " + e.detail
}

func (e *unusableError) Unwrap() []error { return []error{ErrVerifiedUnusable, ErrRelayCorrupt} }

func unusable(format string, args ...any) error {
	return &unusableError{detail: fmt.Sprintf(format, args...)}
}

// Binding ties the copy to the relay it was verified against and to the
// canonical directory it was read from. RelayID and CopySHA256 are filled by
// SaveVerified; the caller supplies RelayDir (absolute and resolved) and
// SavedBy ("init", "attach", "clone", "rotate-key", "retire-peer" or "tick").
type Binding struct {
	RelayID    string `json:"relay_id"`
	RelayDir   string `json:"relay_dir"`
	CopySHA256 string `json:"copy_sha256"`
	SavedBy    string `json:"saved_by"`
}

// ReadVerified loads the stored copy and its binding from localDir (the peer's
// .mtix/relay). It returns ErrVerifiedAbsent when nothing is recorded and an
// ErrVerifiedUnusable (RELAY_META_CORRUPT, naming the local path and the
// permission fix) for a symlink, a non-regular or group- or world-writable
// file, an open directory, a binding that does not match the copy, or an
// invalid record.
func ReadVerified(localDir string) (*Relay, Binding, error) {
	copyPath := filepath.Join(localDir, VerifiedCopyName)
	bindPath := filepath.Join(localDir, VerifiedBindingName)
	if err := checkLocalDir(localDir); err != nil {
		return nil, Binding{}, err
	}
	copyBody, copyErr := readLocalFile(copyPath)
	bindBody, bindErr := readLocalFile(bindPath)
	if errors.Is(copyErr, os.ErrNotExist) && errors.Is(bindErr, os.ErrNotExist) {
		return nil, Binding{}, ErrVerifiedAbsent
	}
	if copyErr != nil {
		return nil, Binding{}, unusable("%s", copyErr)
	}
	if bindErr != nil {
		return nil, Binding{}, unusable("%s", bindErr)
	}
	var doc Relay
	if err := json.Unmarshal(copyBody, &doc); err != nil {
		return nil, Binding{}, unusable("%s is not valid JSON", copyPath)
	}
	if err := doc.validate(); err != nil {
		return nil, Binding{}, unusable("%s: %v", copyPath, err)
	}
	var bind Binding
	if err := json.Unmarshal(bindBody, &bind); err != nil {
		return nil, Binding{}, unusable("%s is not valid JSON", bindPath)
	}
	sum := sha256.Sum256(copyBody)
	if bind.RelayID != doc.RelayID || bind.CopySHA256 != hex.EncodeToString(sum[:]) {
		return nil, Binding{}, unusable("%s does not match %s (a write was interrupted or a file was changed)", bindPath, copyPath)
	}
	return &doc, bind, nil
}

// checkLocalDir refuses a link, a non-directory or a directory open to others.
func checkLocalDir(dir string) error {
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return ErrVerifiedAbsent
	case err != nil:
		return unusable("%s: %v", dir, err)
	case !info.IsDir():
		return unusable("%s is not a directory (fix: chmod 700 %s)", dir, dir)
	case info.Mode().Perm()&0o077 != 0:
		return unusable("%s is open to other users (fix: chmod 600 %s %s; chmod 700 %s)", dir,
			filepath.Join(dir, VerifiedCopyName), filepath.Join(dir, VerifiedBindingName), dir)
	}
	return nil
}

// readLocalFile reads one regular, owner-only file; a missing file keeps
// os.ErrNotExist so the caller can tell absent from unusable.
func readLocalFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is a link or not a regular file", path)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("%s is group- or world-writable (fix: chmod 600 %s)", path, path)
	}
	body, err := os.ReadFile(path) // #nosec G304 -- fixed file name inside the peer's local relay directory
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return body, nil
}

// SaveVerified records doc as this peer's verified copy and binds it to
// bind.RelayDir, enforcing mode against the stored copy (MTIX-291.1). The
// caller holds the relay-verified lock and has run the handshake. Each file is
// written atomically (temp file, 0600, sync, rename, directory sync); the copy
// goes first and the binding second, so an interrupted save reads as no usable
// copy. A symlink at either target refuses.
func SaveVerified(localDir string, doc *Relay, bind Binding, mode SaveMode) error {
	return saveVerified(realFS{}, localDir, doc, bind, mode)
}

// fsOps is the filesystem a verified-copy save writes through (FR-21 section
// 5.6, MTIX-64.9.5.2). SaveVerified passes realFS; a test passes a fake to
// show how a failed temp file, rename or directory open is reported.
type fsOps interface {
	CreateTemp(dir, pattern string) (*os.File, error)
	Rename(oldpath, newpath string) error
	Open(name string) (*os.File, error)
}

// realFS is the operating system's filesystem.
type realFS struct{}

// CreateTemp creates a temp file in dir.
func (realFS) CreateTemp(dir, pattern string) (*os.File, error) { return os.CreateTemp(dir, pattern) }

// Rename replaces newpath with oldpath.
func (realFS) Rename(oldpath, newpath string) error { return os.Rename(oldpath, newpath) }

// Open opens a path the caller fixed inside the peer's own local relay directory.
func (realFS) Open(name string) (*os.File, error) {
	return os.Open(name) // #nosec G304 -- the peer's own local relay directory
}

// saveVerified is SaveVerified writing through fs.
func saveVerified(fs fsOps, localDir string, doc *Relay, bind Binding, mode SaveMode) error {
	if err := doc.validate(); err != nil {
		return fmt.Errorf("save verified copy: %w", err)
	}
	if !filepath.IsAbs(bind.RelayDir) || bind.SavedBy == "" {
		return fmt.Errorf("save verified copy: relay dir %q does not resolve; not recording a verified copy", bind.RelayDir)
	}
	body, err := marshal(doc)
	if err != nil {
		return err
	}
	skip, err := enforceSaveMode(localDir, doc, bind, mode, body)
	if err != nil || skip {
		return err
	}
	if err = errors.Join(os.MkdirAll(localDir, verifiedDirMode), os.Chmod(localDir, verifiedDirMode)); err != nil {
		return fmt.Errorf("prepare %s: %w", localDir, err)
	}
	sum := sha256.Sum256(body)
	bind.RelayID, bind.CopySHA256 = doc.RelayID, hex.EncodeToString(sum[:])
	bindBody, err := json.MarshalIndent(bind, "", "  ")
	if err != nil {
		return fmt.Errorf("encode binding: %w", err)
	}
	if copyErr := writeAtomic(fs, localDir, VerifiedCopyName, body); copyErr != nil {
		return copyErr
	}
	return writeAtomic(fs, localDir, VerifiedBindingName, append(bindBody, '\n'))
}

// enforceSaveMode applies the mode rules to the stored copy; skip means the
// stored copy and binding already equal the request.
func enforceSaveMode(localDir string, doc *Relay, bind Binding, mode SaveMode, body []byte) (skip bool, err error) {
	if mode < SaveCreate || mode > SaveReplace {
		return false, fmt.Errorf("save verified copy: unknown mode %d", mode)
	}
	prior, priorBind, readErr := ReadVerified(localDir)
	if readErr != nil && !errors.Is(readErr, ErrVerifiedAbsent) && !errors.Is(readErr, ErrVerifiedUnusable) {
		return false, readErr
	}
	if modeErr := checkModeAgainstPrior(mode, readErr == nil, prior); modeErr != nil {
		return false, modeErr
	}
	if readErr != nil || (mode == SaveReplace && prior.RelayID != doc.RelayID) {
		return false, nil
	}
	if succErr := prior.CheckSuccessor(doc); succErr != nil {
		return false, succErr
	}
	old, err := marshal(prior)
	if err != nil {
		return false, err
	}
	return bytes.Equal(old, body) && priorBind.RelayDir == bind.RelayDir, nil
}

// checkModeAgainstPrior refuses a Create over a copy and a Successor over none.
func checkModeAgainstPrior(mode SaveMode, have bool, prior *Relay) error {
	switch {
	case mode == SaveCreate && have:
		return fmt.Errorf("%w: relay %s", ErrVerifiedExists, prior.RelayID)
	case mode == SaveSuccessor && !have:
		return fmt.Errorf("save verified copy: %w", ErrVerifiedAbsent)
	}
	return nil
}

// writeAtomic writes dir/name through a same-directory temp file.
func writeAtomic(fs fsOps, dir, name string, body []byte) error {
	target := filepath.Join(dir, name)
	if info, err := os.Lstat(target); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("save verified copy: %s is a link or not a regular file", target)
	}
	tmp, err := fs.CreateTemp(dir, ".tmp-"+name+"-*")
	if err != nil {
		return fmt.Errorf("create temp in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	werr := errors.Join(tmp.Chmod(verifiedFileMode), writeAll(tmp, body), tmp.Sync(), tmp.Close())
	if werr != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("write %s: %w", target, werr)
	}
	if err := fs.Rename(tmpName, target); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("replace %s: %w", target, err)
	}
	return syncDir(fs, dir)
}

func writeAll(f *os.File, body []byte) error {
	_, err := f.Write(body)
	return err
}

// syncDir makes a rename durable. Windows cannot sync a directory handle, so
// there the rename's own durability is all the platform offers.
func syncDir(fs fsOps, dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := fs.Open(dir)
	if err != nil {
		return fmt.Errorf("open %s for sync: %w", dir, err)
	}
	return errors.Join(d.Sync(), d.Close())
}
