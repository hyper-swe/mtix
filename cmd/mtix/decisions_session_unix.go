//go:build !windows

// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import "golang.org/x/sys/unix"

// terminalSession returns the session id of this process (getsid), the
// declared evidence.tty_session of a terminal answer.
func terminalSession() *int64 {
	sid, err := unix.Getsid(0)
	if err != nil || sid < 0 {
		return nil
	}
	v := int64(sid)
	return &v
}
