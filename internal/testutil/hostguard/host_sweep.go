// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package hostguard

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// staleUnparsableAge is how old a scratch root whose name does not encode an
	// owner (the pre-MTIX-322 name format) must be before the sweep reclaims it.
	staleUnparsableAge = 6 * time.Hour
	// unknownStart is written into the root name when the process start identity
	// cannot be read on this platform.
	unknownStart = "0"
)

// sweepConfig carries everything the stale-scratch sweep depends on, so tests
// inject the clock and the process-liveness probe without package-level seams
// (MTIX-322).
type sweepConfig struct {
	// Now is the clock used for the unparsable-name age rule.
	Now func() time.Time
	// Alive reports whether the process named by a root name still runs. start is
	// the start identity from the name ("" when it was unknown).
	Alive func(pid int, start string) bool
	// OwnPID is the current process id; a root whose name carries it is never swept.
	OwnPID int
	// OwnRoot is the base name of this process's own scratch root, never swept.
	OwnRoot string
	// MaxAge is the minimum age of a root with an unparsable name before it is swept.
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
		MaxAge:  staleUnparsableAge,
		Stderr:  os.Stderr,
	}
}

// scratchPattern returns the os.MkdirTemp pattern for this process's scratch
// root: mtix-host-<pid>-<starttime>-, so a later run can tell whether the owner
// still runs without any file inside the root (MTIX-322). starttime is "0"
// where the platform cannot report it.
func scratchPattern() string {
	pid := os.Getpid()
	start := processStart(pid)
	if start == "" {
		start = unknownStart
	}
	return fmt.Sprintf("%s%d-%s-", scratchPrefix, pid, start)
}

// parseOwnerName extracts the owner from a root name of the form
// mtix-host-<pid>-<starttime>-<random>. It reports ok=false for any other name,
// including the old mtix-host-<random> format and a non-positive pid.
func parseOwnerName(name string) (pid int, start string, ok bool) {
	parts := strings.SplitN(strings.TrimPrefix(name, scratchPrefix), "-", 3)
	if len(parts) != 3 || parts[1] == "" || parts[2] == "" {
		return 0, "", false
	}
	n, err := strconv.Atoi(parts[0])
	if err != nil || n <= 0 {
		return 0, "", false
	}
	if parts[1] == unknownStart {
		return n, "", true
	}
	return n, parts[1], true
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
// Removal reuses removeTree, which works through an os.Root handle, so symlinks
// are unlinked, never followed, and nothing outside the root is touched.
func (c sweepConfig) sweep(base string) error {
	entries, err := os.ReadDir(base)
	if err != nil {
		return fmt.Errorf("list scratch base %s: %w", base, err)
	}
	var errs []error
	for _, e := range entries {
		if !c.isStale(e) {
			continue
		}
		rmErr := removeTree(filepath.Join(base, e.Name()))
		if rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) { // not-exist: another process swept it first
			errs = append(errs, fmt.Errorf("sweep %s: %w", e.Name(), rmErr))
		}
	}
	return errors.Join(errs...)
}

// isStale decides whether one directory entry of the scratch base is a
// reclaimable leftover. Only real directories named mtix-host-* qualify; the
// current process's own root never does.
func (c sweepConfig) isStale(e fs.DirEntry) bool {
	name := e.Name()
	if !strings.HasPrefix(name, scratchPrefix) || !e.IsDir() || name == c.OwnRoot {
		return false
	}
	if pid, start, ok := parseOwnerName(name); ok {
		return pid != c.OwnPID && !c.Alive(pid, start)
	}
	info, err := e.Info()
	if err != nil {
		return false
	}
	return c.Now().Sub(info.ModTime()) > c.MaxAge
}

// processAlive reports whether pid still runs and, when start is known and
// readable, whether it is still the same process (a reused pid has another
// start identity). When liveness cannot be determined it answers true, so the
// sweep keeps the directory.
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
