// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import "os"

// Do not enable session writes without a private file and lock implementation.
func openSessionRoot(string, bool) (*os.Root, error)               { return nil, errSessionStore }
func sessionSubdir(*os.Root, string, bool, bool) (*os.Root, error) { return nil, errSessionStore }
func sessionFile(*os.Root, string, int) (*os.File, error)          { return nil, errSessionStore }
func sessionLock(*os.Root, string, bool) (*os.File, error)         { return nil, errSessionStore }

func sessionBoardKey(os.FileInfo) string { return "" }
