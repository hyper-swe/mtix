// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package hostguard

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// ownerMarkerName is the file inside each scratch root that records which
	// process created it (MTIX-322).
	ownerMarkerName = ".owner"
	// staleNoMarkerAge is how old a scratch root without a usable owner marker
	// must be before the sweep reclaims it.
	staleNoMarkerAge = 6 * time.Hour
	// markerMaxBytes bounds how much of a marker the sweep reads.
	markerMaxBytes = 256
)

// sweepConfig carries everything the stale-scratch sweep depends on, so tests
// inject the clock and the process-liveness probe without package-level seams
// (MTIX-322).
type sweepConfig struct {
	// Now is the clock used for the no-marker age rule.
	Now func() time.Time
	// Alive reports whether the process named by a marker still runs. start is
	// the start identity recorded in the marker ("" when none was recorded).
	Alive func(pid int, start string) bool
	// OwnPID is the current process id; a root whose marker names it is never swept.
	OwnPID int
	// OwnRoot is the base name of this process's own scratch root, never swept.
	OwnRoot string
	// MaxAge is the minimum age of a marker-less root before it is swept.
	MaxAge time.Duration
	// Stderr receives sweep errors; a sweep never fails the test.
	Stderr io.Writer
}

// defaultSweepConfig returns the production configuration.
func defaultSweepConfig() sweepConfig {
	return sweepConfig{
		Now:     time.Now,
		Alive:   processAlive,
		OwnPID:  os.Getpid(),
		OwnRoot: filepath.Base(os.Getenv(RootEnv)),
		MaxAge:  staleNoMarkerAge,
		Stderr:  os.Stderr,
	}
}

// sweepStaleScratch reclaims scratch roots left behind by killed test binaries
// under base (MTIX-322). It is fail-soft: errors are logged to stderr only.
func sweepStaleScratch(base string) {
	defaultSweepConfig().sweepAndLog(base)
}

func (c sweepConfig) sweepAndLog(base string) {
	if err := c.sweep(base); err != nil {
		fmt.Fprintln(c.Stderr, "host config isolation sweep:", err)
	}
}

// sweep removes stale mtix-host-* directories that are direct children of base.
// Nothing outside base/mtix-host-* is ever touched: every removal goes through
// an os.Root handle, so symlinks are unlinked, never followed.
func (c sweepConfig) sweep(base string) error {
	root, err := os.OpenRoot(base)
	if err != nil {
		return fmt.Errorf("open scratch base %s: %w", base, err)
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	errs := []error{}
	if err != nil {
		errs = append(errs, fmt.Errorf("list scratch base %s: %w", base, err))
	}
	for _, e := range entries {
		if !c.isStale(root, e) {
			continue
		}
		if rmErr := removeScoped(root, e.Name()); rmErr != nil {
			errs = append(errs, fmt.Errorf("sweep %s: %w", e.Name(), rmErr))
		}
	}
	if closeErr := root.Close(); closeErr != nil {
		errs = append(errs, fmt.Errorf("close scratch base: %w", closeErr))
	}
	return errors.Join(errs...)
}

// isStale decides whether one directory entry of the scratch base is a
// reclaimable leftover. Only real directories named mtix-host-* qualify; the
// current process's own root never does.
func (c sweepConfig) isStale(root *os.Root, e fs.DirEntry) bool {
	name := e.Name()
	if !strings.HasPrefix(name, scratchPrefix) || !e.IsDir() || name == c.OwnRoot {
		return false
	}
	if pid, start, ok := readOwnerMarker(root, name); ok {
		return pid != c.OwnPID && !c.Alive(pid, start)
	}
	info, err := e.Info()
	if err != nil {
		return false
	}
	return c.Now().Sub(info.ModTime()) > c.MaxAge
}

// readOwnerMarker parses base/name/.owner ("<pid> [<start identity>]").
func readOwnerMarker(root *os.Root, name string) (pid int, start string, ok bool) {
	f, err := root.Open(path.Join(name, ownerMarkerName))
	if err != nil {
		return 0, "", false
	}
	data, readErr := io.ReadAll(io.LimitReader(f, markerMaxBytes))
	closeErr := f.Close()
	if readErr != nil || closeErr != nil {
		return 0, "", false
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0, "", false
	}
	n, convErr := strconv.Atoi(fields[0])
	if convErr != nil || n <= 0 {
		return 0, "", false
	}
	if len(fields) > 1 {
		start = fields[1]
	}
	return n, start, true
}

// removeScoped deletes base/name: files first, then directories bottom-up,
// through a root-scoped handle so a symlink cannot redirect a removal.
func removeScoped(base *os.Root, name string) error {
	sub, err := base.OpenRoot(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // another process swept it first
		}
		return fmt.Errorf("open %s: %w", name, err)
	}
	var files, dirs []string
	walkErr := fs.WalkDir(sub.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, p)
		} else {
			files = append(files, p)
		}
		return nil
	})
	if walkErr == nil {
		walkErr = removeAll(sub, files, dirs)
	}
	closeErr := sub.Close()
	if walkErr == nil && closeErr == nil {
		walkErr = base.Remove(name)
	}
	if walkErr != nil && !errors.Is(walkErr, fs.ErrNotExist) {
		return walkErr
	}
	return closeErr
}

// markOwner records the creating process in a new scratch root so a later run
// can tell a killed test binary's leftovers from a live neighbour's tree.
// Fail-soft: without a marker the root is reclaimed by the age rule instead.
func markOwner(root string) {
	pid := os.Getpid()
	body := fmt.Sprintf("%d %s\n", pid, processStart(pid))
	if err := os.WriteFile(filepath.Join(root, ownerMarkerName), []byte(body), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "host config isolation owner marker:", err)
	}
}

// processAlive reports whether pid still runs and, when start is recorded and
// readable, whether it is still the same process (a reused pid has another start
// identity). When liveness cannot be determined it answers true, so the sweep
// keeps the directory.
func processAlive(pid int, start string) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return true
	}
	if sigErr := proc.Signal(syscall.Signal(0)); errors.Is(sigErr, os.ErrProcessDone) || errors.Is(sigErr, syscall.ESRCH) {
		return false
	}
	if start == "" {
		return true
	}
	current := processStart(pid)
	return current == "" || current == start
}

// processStart returns the start identity of pid: the starttime field of
// /proc/<pid>/stat on Linux. Other operating systems have no /proc, so it
// returns "" and liveness falls back to the pid alone.
func processStart(pid int) string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	return parseStartTime(string(data))
}

// parseStartTime extracts field 22 (starttime) from a /proc/<pid>/stat line.
// The command name (field 2) may contain spaces, so parsing starts after the
// last ')'.
func parseStartTime(stat string) string {
	i := strings.LastIndex(stat, ")")
	if i < 0 {
		return ""
	}
	fields := strings.Fields(stat[i+1:])
	if len(fields) < 20 {
		return ""
	}
	return fields[19]
}
