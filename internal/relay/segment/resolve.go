// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package segment

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
)

// ResolveRoot resolves the operator-configured relay root to its resolved path
// (MTIX-321). The root itself may be a symlink, for example to a mounted
// drive. Every operating path resolves it once, here, and then works under
// the returned resolved path, so a link retargeted afterwards cannot redirect
// later reads or writes. Symlinks below the root stay RELAY_SYMLINK
// (FR-21 §5.1); they are checked by EnsureDir and the walkers, not here.
//
// A root that does not exist yet is returned unchanged: EnsureDir creates
// it, and the metadata read refuses it before anything is written.
func ResolveRoot(root string) (string, error) {
	resolved, err := filepath.EvalSymlinks(root)
	if err == nil {
		return resolved, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return root, nil
	}
	return "", fmt.Errorf("resolve relay root %s: %w", root, err)
}
