// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// Package mtix_test contains project-level scaffolding verification tests.
// These tests validate MTIX-1.2.1 (go.mod), MTIX-1.2.2 (directory structure),
// MTIX-1.2.3 (Makefile), and MTIX-1.2.4 (.golangci.yml).
package mtix_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// projectRoot returns the absolute path to the project root.
func projectRoot(t *testing.T) string {
	t.Helper()

	_, filename, _, ok := runtime.Caller(0)
	require.True(t, ok, "failed to get caller info")
	return filepath.Dir(filename)
}

// TestGoMod_Exists verifies go.mod exists at project root (MTIX-1.2.1).
func TestGoMod_Exists(t *testing.T) {
	root := projectRoot(t)
	goModPath := filepath.Join(root, "go.mod")
	_, err := os.Stat(goModPath)
	assert.NoError(t, err, "go.mod should exist at project root")
}

// TestGoMod_CorrectModulePath verifies the module path is correct (MTIX-1.2.1).
func TestGoMod_CorrectModulePath(t *testing.T) {
	root := projectRoot(t)
	content, err := os.ReadFile(filepath.Join(root, "go.mod"))
	require.NoError(t, err)

	assert.Contains(t, string(content), "module github.com/hyper-swe/mtix",
		"go.mod should declare correct module path")
}

// TestGoMod_AllApprovedDepsPresent verifies all approved dependencies
// are listed in go.mod (MTIX-1.2.1).
func TestGoMod_AllApprovedDepsPresent(t *testing.T) {
	root := projectRoot(t)
	content, err := os.ReadFile(filepath.Join(root, "go.mod"))
	require.NoError(t, err)

	goMod := string(content)

	// Only check dependencies that are actually used in the codebase.
	// Viper is approved but not used (we use StaticConfig instead).
	approvedDeps := []string{
		"modernc.org/sqlite",
		"github.com/spf13/cobra",
		"github.com/gorilla/websocket",
		"google.golang.org/grpc",
		"google.golang.org/protobuf",
		"github.com/stretchr/testify",
		"github.com/oklog/ulid/v2",
	}

	for _, dep := range approvedDeps {
		assert.Contains(t, goMod, dep,
			"go.mod should contain approved dependency: %s", dep)
	}
}

// TestGoMod_GoVersionAtLeast122 verifies the Go version directive is 1.22+.
func TestGoMod_GoVersionAtLeast122(t *testing.T) {
	root := projectRoot(t)
	content, err := os.ReadFile(filepath.Join(root, "go.mod"))
	require.NoError(t, err)

	goMod := string(content)

	// Check for go 1.22 or higher using a more flexible approach.
	// Extract the go version line and parse the version number.
	lines := strings.Split(goMod, "\n")
	var goVersionLine string
	for _, line := range lines {
		if strings.HasPrefix(line, "go ") {
			goVersionLine = line
			break
		}
	}

	assert.NotEmpty(t, goVersionLine, "go.mod should contain a 'go' version directive")

	// Check that version is at least 1.22.
	// Valid formats: "go 1.22", "go 1.22.0", "go 1.23", "go 1.25.0", etc.
	hasValidGoVersion := strings.HasPrefix(goVersionLine, "go 1.22") ||
		strings.HasPrefix(goVersionLine, "go 1.23") ||
		strings.HasPrefix(goVersionLine, "go 1.24") ||
		strings.HasPrefix(goVersionLine, "go 1.25") ||
		strings.HasPrefix(goVersionLine, "go 1.26") ||
		strings.HasPrefix(goVersionLine, "go 2.")
	assert.True(t, hasValidGoVersion, "go.mod should specify Go 1.22+ (found: %s)", goVersionLine)
}

// TestProjectStructure_AllDirectoriesExist verifies all required directories
// from REQUIREMENTS.md Section 6 exist (MTIX-1.2.2).
func TestProjectStructure_AllDirectoriesExist(t *testing.T) {
	root := projectRoot(t)

	requiredDirs := []string{
		"cmd/mtix",
		"internal/model",
		"internal/store/sqlite",
		"internal/service",
		"internal/api/http",
		"internal/api/grpc",
		"internal/mcp",
		"internal/docs/templates",
		"internal/testutil",
		"internal/integration",
		"proto/mtix/v1",
		"web/src/components",
		"web/src/hooks",
		"web/public",
		"sdk/python/mtix",
		"e2e",
		"docs",
	}

	for _, dir := range requiredDirs {
		dirPath := filepath.Join(root, dir)
		info, err := os.Stat(dirPath)
		if assert.NoError(t, err, "directory %s should exist", dir) {
			assert.True(t, info.IsDir(), "%s should be a directory", dir)
		}
	}
}

// TestMakefile_Exists verifies Makefile exists at project root (MTIX-1.2.3).
func TestMakefile_Exists(t *testing.T) {
	root := projectRoot(t)
	_, err := os.Stat(filepath.Join(root, "Makefile"))
	assert.NoError(t, err, "Makefile should exist at project root")
}

// TestMakefile_HasRequiredTargets verifies all required build targets (MTIX-1.2.3).
func TestMakefile_HasRequiredTargets(t *testing.T) {
	root := projectRoot(t)
	content, err := os.ReadFile(filepath.Join(root, "Makefile"))
	require.NoError(t, err)

	makefile := string(content)

	requiredTargets := []string{
		"build:",
		"test:",
		"test-race:",
		"test-cover:",
		"lint:",
		"security-scan:",
		"bench:",
		"clean:",
		"verify:",
	}

	for _, target := range requiredTargets {
		assert.Contains(t, makefile, target,
			"Makefile should contain target: %s", target)
	}
}

// TestGolangciConfig_Exists verifies .golangci.yml exists (MTIX-1.2.4).
func TestGolangciConfig_Exists(t *testing.T) {
	root := projectRoot(t)
	_, err := os.Stat(filepath.Join(root, ".golangci.yml"))
	assert.NoError(t, err, ".golangci.yml should exist at project root")
}

// TestGolangciConfig_AllRequiredLintersEnabled verifies required linters (MTIX-1.2.4).
func TestGolangciConfig_AllRequiredLintersEnabled(t *testing.T) {
	root := projectRoot(t)
	content, err := os.ReadFile(filepath.Join(root, ".golangci.yml"))
	require.NoError(t, err)

	config := string(content)

	requiredLinters := []string{
		"gosec",
		"govet",
		"staticcheck",
		"errcheck",
		"gocritic",
		"ineffassign",
		"misspell",
		"gocyclo",
		"gocognit",
	}

	for _, linter := range requiredLinters {
		assert.Contains(t, config, linter,
			".golangci.yml should enable linter: %s", linter)
	}
}

// TestGolangciConfig_ComplexityLimitsSet verifies complexity limits (MTIX-1.2.4).
func TestGolangciConfig_ComplexityLimitsSet(t *testing.T) {
	root := projectRoot(t)
	content, err := os.ReadFile(filepath.Join(root, ".golangci.yml"))
	require.NoError(t, err)

	config := string(content)

	// Verify cyclomatic complexity limit of 15.
	assert.Contains(t, config, "min-complexity: 15",
		"gocyclo should be set to max complexity 15")

	// Verify cognitive complexity limit of 20.
	assert.Contains(t, config, "min-complexity: 20",
		"gocognit should be set to max complexity 20")
}

// isUntrackedToolDir reports whether a directory name is a version-control,
// tool-state or dependency directory that is never tracked on main, so a
// patch backup inside it is not a repository file. internal-docs is a
// gitignored separate checkout inside developers' trees (.gitignore line 114,
// "internal-docs/"), so it is not part of this repository either.
func isUntrackedToolDir(name string) bool {
	switch name {
	case ".git", ".mgit", ".hyperswe", ".claude", ".codex-lane", ".idea",
		".vscode", ".cursor", ".playwright-mcp", "node_modules", "internal-docs":
		return true
	}
	return false
}

// findPatchBackups walks root and returns the sorted, root-relative paths of
// every non-directory entry ending in .orig or .rej. Symlinks are reported by
// their own name and never followed, so a symlinked directory is not entered.
// Directories below the root that are untracked tool or output directories
// (see isUntrackedToolDir) are skipped; tracked dot directories such as
// .github, .claude-plugin, .codex-plugin, .agents and .mtix are scanned.
func findPatchBackups(root string) ([]string, error) {
	var found []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != root && isUntrackedToolDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".orig") || strings.HasSuffix(d.Name(), ".rej") {
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return fmt.Errorf("relative path of %s: %w", path, relErr)
			}
			found = append(found, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", root, err)
	}
	sort.Strings(found)
	return found, nil
}

// TestFindPatchBackups_TreeShapes_ReportsOnlyOrigAndRej exercises the walk
// on temporary trees: which files are reported and which directories are skipped.
func TestFindPatchBackups_TreeShapes_ReportsOnlyOrigAndRej(t *testing.T) {
	tests := []struct {
		name  string
		files []string
		want  []string
	}{
		{"clean tree", []string{"main.go", "pkg/a.go"}, nil},
		{"orig at root", []string{"a.orig", "main.go"}, []string{"a.orig"}},
		{"nested rej", []string{"x/y.rej", "x/z.go"}, []string{"x/y.rej"}},
		{"node_modules ignored", []string{"node_modules/p/a.orig", "web/node_modules/b.rej"}, nil},
		{"untracked tool directories ignored", []string{
			".git/a.orig", ".mgit/a.orig", ".hyperswe/b.rej", ".claude/c.orig", ".codex-lane/d.rej",
			".idea/e.orig", ".vscode/f.orig", ".cursor/g.rej", ".playwright-mcp/h.orig",
		}, nil},
		{"gitignored internal-docs checkout ignored", []string{"internal-docs/x.orig", "internal-docs/d/y.rej"}, nil},
		{"tracked dot directories scanned", []string{
			".github/x.orig", ".claude-plugin/y.rej", ".codex-plugin/z.orig", ".agents/a.rej", ".mtix/b.orig",
		}, []string{
			".agents/a.rej", ".claude-plugin/y.rej", ".codex-plugin/z.orig", ".github/x.orig", ".mtix/b.orig",
		}},
		{"sorted by path string not walk order", []string{"a/y.orig", "a.d/x.orig"},
			[]string{"a.d/x.orig", "a/y.orig"}},
		{"similar names not matched", []string{"foo.original", "bar.rejected", "orig", "rej"}, nil},
		{"several sorted", []string{"z.rej", "a/b.orig", "m.orig"}, []string{"a/b.orig", "m.orig", "z.rej"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			for _, f := range tt.files {
				p := filepath.Join(root, filepath.FromSlash(f))
				require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
				require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))
			}
			got, err := findPatchBackups(root)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestFindPatchBackups_RootInsideToolDirectory_StillScanned pins that the
// skip set applies only below the root: a root that is itself named like a
// tool directory is scanned.
func TestFindPatchBackups_RootInsideToolDirectory_StillScanned(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".claude")
	require.NoError(t, os.MkdirAll(root, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.orig"), []byte("x"), 0o600))

	got, err := findPatchBackups(root)
	require.NoError(t, err)
	assert.Equal(t, []string{"a.orig"}, got)
}

// TestFindPatchBackups_Symlinks_ReportsFileLinksAndNeverFollowsDirLinks pins
// symlink behaviour: a link named *.orig is reported by its own name, and a
// link to a directory is not entered.
func TestFindPatchBackups_Symlinks_ReportsFileLinksAndNeverFollowsDirLinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "b.orig"), []byte("x"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "real.go"), []byte("x"), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(root, "real.go"), filepath.Join(root, "link.orig")))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "dirlink")))

	got, err := findPatchBackups(root)
	require.NoError(t, err)
	assert.Equal(t, []string{"link.orig"}, got)
}

// TestFindPatchBackups_WalkFailures_ReturnWrappedError verifies a missing root
// and an unreadable subdirectory surface as errors instead of a clean result.
func TestFindPatchBackups_WalkFailures_ReturnWrappedError(t *testing.T) {
	t.Run("missing root", func(t *testing.T) {
		got, err := findPatchBackups(filepath.Join(t.TempDir(), "absent"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "walk ")
		assert.Nil(t, got)
	})
	t.Run("unreadable subdirectory", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root ignores directory permissions")
		}
		root := t.TempDir()
		sub := filepath.Join(root, "locked")
		require.NoError(t, os.MkdirAll(sub, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(sub, "a.orig"), []byte("x"), 0o600))
		require.NoError(t, os.Chmod(sub, 0o000))
		t.Cleanup(func() { assert.NoError(t, os.Chmod(sub, 0o750)) })

		got, err := findPatchBackups(root)
		require.Error(t, err)
		assert.Nil(t, got)
	})
}

// TestProjectStructure_NoPatchBackupFiles fails naming every
// *.orig or *.rej file in the source tree.
func TestProjectStructure_NoPatchBackupFiles(t *testing.T) {
	found, err := findPatchBackups(projectRoot(t))
	require.NoError(t, err)
	require.Empty(t, found,
		"patch backup files found; remove them (they come from patch(1) applying with an offset or a reject)")
}
