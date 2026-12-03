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
// leaves the root, or that lies in the project's .git directory, is refused.
// A file entry that is a link must resolve to the config file itself: the
// same directory and the same base name, never a sibling, and the target must
// be a regular file. Every refusal wraps
// model.ErrInvalidInput, so a caller changes nothing: nothing is read,
// written or created outside the project. A missing directory, missing file
// or dangling entry returns the path unchanged: the caller reads nothing or
// replaces the entry itself, never a file beyond it.
func ResolveConfigPath(path string) (string, error) {
	resolved, _, err := ResolveConfigPathIdentity(path)
	return resolved, err
}

// ResolveConfigPathIdentity is ResolveConfigPath that also returns the
// identity (os.Stat) of the resolved config directory as the checks saw it,
// so a caller that opens that directory can compare what it opened with what
// was checked (os.SameFile). The identity is nil when the directory does not
// exist.
func ResolveConfigPathIdentity(path string) (string, os.FileInfo, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", nil, invalidConfigPath("resolve config path", err)
	}
	dir := filepath.Dir(abs)
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return abs, nil, nil
		}
		return "", nil, invalidConfigPath("resolve config directory", err)
	}
	realRoot, err := filepath.EvalSymlinks(filepath.Dir(dir))
	if err != nil {
		return "", nil, invalidConfigPath("resolve project root", err)
	}
	if !withinDir(realRoot, realDir, true) {
		return "", nil, invalidConfigPath("config directory resolves outside the project", nil)
	}
	if metaErr := refuseMetadataDir(realRoot, realDir); metaErr != nil {
		return "", nil, metaErr
	}
	dirInfo, err := os.Stat(realDir)
	if err != nil {
		return "", nil, invalidConfigPath("stat config directory", err)
	}
	resolved, err := resolveConfigEntry(abs, realDir)
	return resolved, dirInfo, err
}

// resolveConfigEntry resolves the config entry itself inside the checked
// directory. A missing or dangling entry returns abs unchanged.
func resolveConfigEntry(abs, realDir string) (string, error) {
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return abs, nil
		}
		return "", invalidConfigPath("resolve config path", err)
	}
	if nameErr := checkEntryName(abs, resolved, realDir); nameErr != nil {
		return "", nameErr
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

// refuseMetadataDir refuses a config directory that is, or lies below, the
// project's repository metadata directory. The comparison is by file
// identity, never by spelling, so a differently cased path on a case-folding
// filesystem is caught too. The directory and each ancestor up to (not
// including) the project root are compared; nothing is checked when the
// project has no metadata directory.
func refuseMetadataDir(realRoot, realDir string) error {
	gitInfo, err := os.Stat(filepath.Join(realRoot, ".git"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return invalidConfigPath("stat repository metadata directory", err)
	}
	for dir := realDir; dir != realRoot; dir = filepath.Dir(dir) {
		info, statErr := os.Stat(dir)
		if statErr != nil {
			return invalidConfigPath("stat config directory", statErr)
		}
		if os.SameFile(info, gitInfo) {
			return invalidConfigPath("config directory resolves into the repository metadata directory", nil)
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return nil
}

// checkEntryName refuses an entry that is a link whose fully resolved path is
// not the config file itself: the same directory and the same base name. A
// link to a sibling file, or to a file in another directory, is refused. An
// entry that is not a link is the config file by definition.
func checkEntryName(abs, resolved, realDir string) error {
	info, err := os.Lstat(abs)
	if err != nil {
		return invalidConfigPath("stat config entry", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	if resolved != filepath.Join(realDir, filepath.Base(abs)) {
		return invalidConfigPath("config entry is a link to a file other than the config file", nil)
	}
	return nil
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
