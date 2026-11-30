// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Names inside .mtix/logs/ used by the daemon's own log (MTIX-259.2).
const (
	// daemonLogName is the live file; rotated files are daemonLogName + ".N".
	daemonLogName = "daemon.log"
	// daemonLogStateName is the small state file that records the last
	// rotation or open failure so doctor can report it (MTIX-259.2).
	daemonLogStateName = "daemon.log.rotation.json"
	// daemonLogRotatingSuffix names the live file while a rotation is in flight.
	daemonLogRotatingSuffix = ".rotating"
	// daemonLogRotateBackoff is how long, on the injected clock, a failed
	// rotation waits before the next attempt; lines keep being appended.
	daemonLogRotateBackoff = time.Minute
)

// daemonLogRotationState is the content of the failure record.
type daemonLogRotationState struct {
	FailedAt string `json:"failed_at"`
	Error    string `json:"error"`
}

// stderrWriter writes to the current os.Stderr, which the service supervisor
// captures. It is the rotator's fallback when it cannot write its own file.
type stderrWriter struct{}

func (stderrWriter) Write(p []byte) (int, error) { return os.Stderr.Write(p) }

// daemonLogRotator is a stdlib size-capped rotating io.Writer for
// .mtix/logs/daemon.log (MTIX-259.2). The live file never exceeds maxSize
// bytes: a write that would pass the cap first rotates daemon.log to
// daemon.log.1 (shifting .1 to .2 and so on, dropping the file beyond keep),
// so the whole log occupies at most maxSize x (keep+1) bytes. Files are 0600;
// a symlink or other non-regular file at any log path, or a symlinked log
// directory, is refused, never followed. The file is opened on the first
// write, so a process that never logs creates nothing.
//
// A line is never dropped: when the live file cannot be opened the line goes
// to the fallback writer (stderr) and the failure is recorded in
// daemonLogStateName. A rotation that fails is recorded too; it first renames
// the live file aside, so a failure there touches no rotated history, and it
// is not retried for daemonLogRotateBackoff while lines keep being appended.
// Until Arm is called a held rotator (see holdUntilArmed) writes only to the
// fallback, so a process that does not own the daemon lock never rotates.
type daemonLogRotator struct {
	mu         sync.Mutex
	dir        string
	maxSize    int64
	keep       int
	clock      func() time.Time
	fallback   io.Writer
	f          *os.File
	size       int64
	held       bool
	nextRotate time.Time
	recorded   string
	afterCheck func() // test seam: runs between the path check and the open
}

// newDaemonLogRotator returns a rotator over dir with the given cap and keep
// count. maxSize must be at least 2 and keep at least 1.
func newDaemonLogRotator(dir string, maxSize int64, keep int, clock func() time.Time) (*daemonLogRotator, error) {
	if maxSize < 2 || keep < 1 || clock == nil {
		return nil, fmt.Errorf("daemon log rotator: max size %d, keep %d and a clock are required", maxSize, keep)
	}
	return &daemonLogRotator{dir: dir, maxSize: maxSize, keep: keep, clock: clock, fallback: stderrWriter{}}, nil
}

// holdUntilArmed makes the rotator write to the fallback only, until Arm.
func (r *daemonLogRotator) holdUntilArmed() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.held = true
}

// Arm lets a held rotator open, write and rotate its files. The daemon calls
// it once it holds the daemon lifetime lock, so only the lock holder rotates.
func (r *daemonLogRotator) Arm() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.held = false
}

// Write appends p, rotating first when p would pass the cap. A record longer
// than the cap is truncated to the cap (ending in a newline) so the bound
// holds. It reports len(p) once the line is written to the file or the
// fallback, as io.Writer requires.
func (r *daemonLogRotator) Write(orig []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.held {
		return r.toFallback(orig, nil)
	}
	p := orig
	if int64(len(p)) > r.maxSize {
		p = append(append([]byte{}, p[:r.maxSize-1]...), '\n')
	}
	var rotErr error
	if r.f == nil {
		// A prune failure still leaves the file open: log the line, report both.
		rotErr = r.openLive()
		if r.f == nil {
			return r.toFallback(orig, errors.Join(rotErr, r.recordFailureOnce(rotErr)))
		}
		if r.recorded != "" { // the file opens again: an open failure recorded earlier is over
			r.recorded = ""
			rotErr = errors.Join(rotErr, r.clearState())
		}
	}
	if r.size > 0 && r.size+int64(len(p)) > r.maxSize && !r.clock().Before(r.nextRotate) {
		rotErr = errors.Join(rotErr, r.rotate())
	}
	if r.f == nil {
		return r.toFallback(orig, rotErr)
	}
	w, err := r.f.Write(p)
	r.size += int64(w)
	if err != nil {
		return r.toFallback(orig, errors.Join(rotErr, fmt.Errorf("write %s: %w", daemonLogName, err)))
	}
	return len(orig), rotErr
}

// toFallback sends a line the file could not take to the fallback writer.
func (r *daemonLogRotator) toFallback(p []byte, cause error) (int, error) {
	if _, err := r.fallback.Write(p); err != nil {
		return 0, errors.Join(cause, fmt.Errorf("fallback log writer: %w", err))
	}
	return len(p), cause
}

// Close closes the live file; a later Write reopens it.
func (r *daemonLogRotator) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	if err != nil {
		return fmt.Errorf("close %s: %w", daemonLogName, err)
	}
	return nil
}

// requireRealDir refuses a log directory that exists but is a symlink or any
// other non-directory, so no log or record is written through a link.
func (r *daemonLogRotator) requireRealDir() error {
	info, err := os.Lstat(r.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect log directory %s: %w", r.dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("log directory %s is not a real directory (%s); refusing to follow it", r.dir, info.Mode().Type())
	}
	return nil
}

// openLive opens (creating, mode 0600) the live file without following a
// symlink and prunes rotated files beyond keep. The caller holds r.mu.
func (r *daemonLogRotator) openLive() error {
	if err := r.requireRealDir(); err != nil {
		return err
	}
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return fmt.Errorf("create log directory %s: %w", r.dir, err)
	}
	path := filepath.Join(r.dir, daemonLogName)
	if err := requireRegularOrAbsent(path); err != nil {
		return err
	}
	if r.afterCheck != nil {
		r.afterCheck()
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	fi, err := f.Stat()
	if err != nil {
		return errors.Join(fmt.Errorf("stat %s: %w", path, err), f.Close())
	}
	// A swap between the check above and the open would leave a different
	// file under the name: refuse it rather than write through it.
	if li, lerr := os.Lstat(path); lerr != nil || !li.Mode().IsRegular() || !os.SameFile(fi, li) {
		return errors.Join(fmt.Errorf("%s changed while it was opened; refusing to log through it", path), f.Close())
	}
	if err := f.Chmod(0o600); err != nil {
		return errors.Join(fmt.Errorf("set mode 0600 on %s: %w", path, err), f.Close())
	}
	r.f, r.size = f, fi.Size()
	return r.pruneBeyondKeep()
}

// requireRegularOrAbsent refuses a symlink or any other non-regular file.
func requireRegularOrAbsent(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file (%s); refusing to follow it", path, info.Mode().Type())
	}
	return nil
}

// rotatedPath is the path of rotated file n (1 is the newest).
func (r *daemonLogRotator) rotatedPath(n int) string {
	return filepath.Join(r.dir, daemonLogName+"."+strconv.Itoa(n))
}

// rotate shifts the files up by one and reopens an empty live file. A failure
// is recorded for doctor and backed off; the live file is reopened so the line
// is not lost. The caller holds r.mu.
func (r *daemonLogRotator) rotate() error {
	err := r.shiftFiles()
	if err == nil {
		if err = r.openLive(); err == nil {
			r.nextRotate, r.recorded = time.Time{}, ""
			return r.clearState()
		}
	}
	if r.f == nil {
		err = errors.Join(err, r.openLive())
	}
	r.nextRotate = r.clock().Add(daemonLogRotateBackoff)
	return errors.Join(err, r.recordFailureOnce(err))
}

// shiftFiles moves the live file aside first, so a failure there leaves every
// rotated file untouched, then shifts the rotated files and slots the live
// file in as .1. A failure after the first rename puts the live file back.
func (r *daemonLogRotator) shiftFiles() error {
	live := filepath.Join(r.dir, daemonLogName)
	aside := live + daemonLogRotatingSuffix
	if err := r.f.Close(); err != nil {
		r.f = nil
		return fmt.Errorf("close %s before rotation: %w", daemonLogName, err)
	}
	r.f = nil
	if err := os.Rename(live, aside); err != nil {
		return fmt.Errorf("rotate %s: %w", daemonLogName, err)
	}
	err := r.shiftRotated()
	if err == nil {
		if err = os.Rename(aside, r.rotatedPath(1)); err != nil {
			err = fmt.Errorf("rotate %s: %w", daemonLogName, err)
		}
	}
	if err != nil {
		if rerr := os.Rename(aside, live); rerr != nil {
			err = errors.Join(err, fmt.Errorf("put %s back: %w", daemonLogName, rerr))
		}
	}
	return err
}

func (r *daemonLogRotator) shiftRotated() error {
	if err := os.Remove(r.rotatedPath(r.keep)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("drop oldest rotated log: %w", err)
	}
	for i := r.keep - 1; i >= 1; i-- {
		if err := os.Rename(r.rotatedPath(i), r.rotatedPath(i+1)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("rotate %s.%d: %w", daemonLogName, i, err)
		}
	}
	return nil
}

// pruneBeyondKeep removes rotated files numbered above keep, which remain when
// daemon.log.keep was lowered. Only names of the form daemon.log.<digits> are
// touched, and a symlink is removed as a link, never followed.
func (r *daemonLogRotator) pruneBeyondKeep() error {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return fmt.Errorf("list %s: %w", r.dir, err)
	}
	var errs []error
	for _, e := range entries {
		n, ok := rotatedNumber(e.Name())
		if !ok || n <= r.keep {
			continue
		}
		if rmErr := os.Remove(filepath.Join(r.dir, e.Name())); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("prune %s: %w", e.Name(), rmErr))
		}
	}
	return errors.Join(errs...)
}

// rotatedNumber returns N for a name of the form daemon.log.N (N all digits).
func rotatedNumber(name string) (int, bool) {
	suffix, ok := strings.CutPrefix(name, daemonLogName+".")
	if !ok || suffix == "" {
		return 0, false
	}
	for _, c := range suffix {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(suffix)
	return n, err == nil
}

// recordFailureOnce records cause unless it is the failure already on record,
// so a failure that repeats on every line does not rewrite the file each time.
func (r *daemonLogRotator) recordFailureOnce(cause error) error {
	if cause == nil || cause.Error() == r.recorded {
		return nil
	}
	if err := r.recordFailure(cause); err != nil {
		return err
	}
	r.recorded = cause.Error()
	return nil
}

// recordFailure writes the failure record doctor reads. It writes a 0600 temp
// file in the log directory and renames it over the record, so a link planted
// at the record name is replaced, never followed, and the mode is always 0600.
// It refuses a log directory that is not a real directory.
func (r *daemonLogRotator) recordFailure(cause error) error {
	if err := r.requireRealDir(); err != nil {
		return err
	}
	body, err := json.Marshal(daemonLogRotationState{FailedAt: r.clock().UTC().Format(time.RFC3339), Error: cause.Error()})
	if err != nil {
		return fmt.Errorf("encode failure record: %w", err)
	}
	tmp, err := os.CreateTemp(r.dir, daemonLogStateName+".*.tmp")
	if err != nil {
		return fmt.Errorf("create failure record in %s: %w", r.dir, err)
	}
	_, werr := tmp.Write(append(body, '\n'))
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		return errors.Join(fmt.Errorf("write failure record: %w", err), os.Remove(tmp.Name()))
	}
	path := filepath.Join(r.dir, daemonLogStateName)
	if err := os.Rename(tmp.Name(), path); err != nil {
		return errors.Join(fmt.Errorf("record failure in %s: %w", path, err), os.Remove(tmp.Name()))
	}
	return nil
}

// clearState removes the failure record after a rotation succeeded.
func (r *daemonLogRotator) clearState() error {
	path := filepath.Join(r.dir, daemonLogStateName)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("clear failure record: %w", err)
	}
	return nil
}
