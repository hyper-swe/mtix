//go:build !windows

// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// terminalColumns returns the width of the terminal on stdout, or 0 when it
// cannot be read (not a terminal, or no size reported).
func terminalColumns() int {
	ws, err := unix.IoctlGetWinsize(int(os.Stdout.Fd()), unix.TIOCGWINSZ) //nolint:gosec // G115: a file descriptor fits int.
	if err != nil {
		return 0
	}
	return int(ws.Col)
}
