// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hyper-swe/mtix/internal/model"
)

// ResolveConfigPath returns the path a config read or write really touches.
//
// The config file's directory, once resolved, must lie inside the resolved
// project root (the directory that holds it); a redirected directory that
// leaves the root is refused. The file entry, once resolved, must be a
// regular file strictly inside that resolved directory. Every refusal wraps
// model.ErrInvalidInput, so a caller changes nothing: nothing is read,
// written or created outside the project. A missing directory, missing file
// or dangling entry returns the path unchanged: the caller reads nothing or
// replaces the entry itself, never a file beyond it.
func ResolveConfigPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", invalidConfigPath("resolve config path", err)
	}
	dir := filepath.Dir(abs)
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return abs, nil
		}
		return "", invalidConfigPath("resolve config directory", err)
	}
	realRoot, err := filepath.EvalSymlinks(filepath.Dir(dir))
	if err != nil {
		return "", invalidConfigPath("resolve project root", err)
	}
	if !withinDir(realRoot, realDir, true) {
		return "", invalidConfigPath("config directory resolves outside the project", nil)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return abs, nil
		}
		return "", invalidConfigPath("resolve config path", err)
	}
	if !withinDir(realDir, resolved, false) {
		return "", invalidConfigPath("config file resolves outside its directory", nil)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", invalidConfigPath("stat config file", err)
	}
	if !info.Mode().IsRegular() {
		return "", invalidConfigPath("config file is not a regular file", nil)
	}
	return resolved, nil
}

// withinDir reports whether target lies inside base. When allowEqual is false the
// target must be strictly below base.
func withinDir(base, target string, allowEqual bool) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return allowEqual
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func invalidConfigPath(what string, cause error) error {
	if cause == nil {
		return fmt.Errorf("%s: %w", what, model.ErrInvalidInput)
	}
	return fmt.Errorf("%s: %w: %w", what, model.ErrInvalidInput, cause)
}
