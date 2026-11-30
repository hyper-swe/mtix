// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/hyper-swe/mtix/internal/model"
)

// Daemon own-log settings (MTIX-259.2). The daemon writes .mtix/logs/daemon.log
// through a size-capped rotating writer; these two keys bound it. The total
// the daemon log can occupy is max_size x (keep+1): the live file plus keep
// rotated files.
const (
	// DaemonLogMaxSizeKey is the per-file rotation threshold.
	DaemonLogMaxSizeKey = "daemon.log.max_size"
	// DaemonLogKeepKey is how many rotated files are kept beside the live one.
	DaemonLogKeepKey = "daemon.log.keep"

	// DefaultDaemonLogMaxSize is the liberal beta default: 10 MiB per file.
	DefaultDaemonLogMaxSize int64 = 10 << 20
	// DefaultDaemonLogKeep is the liberal beta default: 5 rotated files, so
	// the daemon log is bounded at 60 MiB.
	DefaultDaemonLogKeep = 5

	// MinDaemonLogMaxSize is the smallest accepted size, so a typo cannot
	// rotate on nearly every line.
	MinDaemonLogMaxSize int64 = 64 << 10
	// MaxDaemonLogMaxSize is the largest accepted size (1 GiB).
	MaxDaemonLogMaxSize int64 = 1 << 30
	// MaxDaemonLogKeep is the largest accepted keep count.
	MaxDaemonLogKeep = 100
)

// ParseDaemonLogMaxSize parses daemon.log.max_size: a whole number of bytes,
// or a whole number with a KiB, MiB or GiB suffix (binary multiples), within
// [MinDaemonLogMaxSize, MaxDaemonLogMaxSize]. Anything else wraps
// model.ErrInvalidInput.
func ParseDaemonLogMaxSize(v string) (int64, error) {
	s := strings.TrimSpace(v)
	mult := int64(1)
	for _, u := range []struct {
		suffix string
		mult   int64
	}{{"KiB", 1 << 10}, {"MiB", 1 << 20}, {"GiB", 1 << 30}} {
		if strings.HasSuffix(s, u.suffix) {
			s, mult = strings.TrimSpace(strings.TrimSuffix(s, u.suffix)), u.mult
			break
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 1 || n > MaxDaemonLogMaxSize/mult {
		return 0, daemonLogSizeError(v)
	}
	bytes := n * mult
	if bytes < MinDaemonLogMaxSize || bytes > MaxDaemonLogMaxSize {
		return 0, daemonLogSizeError(v)
	}
	return bytes, nil
}

func daemonLogSizeError(v string) error {
	return fmt.Errorf("%s must be a whole number of bytes, or a number with a KiB, MiB or GiB suffix, "+
		"between %d bytes and 1GiB (for example 10MiB), not %q: %w",
		DaemonLogMaxSizeKey, MinDaemonLogMaxSize, v, model.ErrInvalidInput)
}

// ParseDaemonLogKeep parses daemon.log.keep: a whole number from 1 to
// MaxDaemonLogKeep. Anything else wraps model.ErrInvalidInput.
func ParseDaemonLogKeep(v string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 1 || n > MaxDaemonLogKeep {
		return 0, fmt.Errorf("%s must be a whole number from 1 to %d, not %q: %w",
			DaemonLogKeepKey, MaxDaemonLogKeep, v, model.ErrInvalidInput)
	}
	return n, nil
}

// DaemonLogMaxSize reports daemon.log.max_size in bytes. An unreadable or
// invalid value (a hand-edited config.yaml) counts as the default.
func (cs *ConfigService) DaemonLogMaxSize() int64 {
	raw, _ := cs.Get(DaemonLogMaxSizeKey)
	n, err := ParseDaemonLogMaxSize(raw)
	if err != nil {
		return DefaultDaemonLogMaxSize
	}
	return n
}

// DaemonLogKeep reports daemon.log.keep. An unreadable or invalid value
// counts as the default.
func (cs *ConfigService) DaemonLogKeep() int {
	raw, _ := cs.Get(DaemonLogKeepKey)
	n, err := ParseDaemonLogKeep(raw)
	if err != nil {
		return DefaultDaemonLogKeep
	}
	return n
}
