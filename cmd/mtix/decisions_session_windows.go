//go:build windows

// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

// terminalSession has no session id on Windows: the evidence omits it.
func terminalSession() *int64 { return nil }
