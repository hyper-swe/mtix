//go:build !windows

// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package oplocal

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func concurrentBoard(n int, root string) ListedBoard {
	id := fmt.Sprintf("%08d-1111-4111-8111-111111111111", n)
	return ListedBoard{Key: id, Path: filepath.Join(root, fmt.Sprintf("checkout-%d", n)), StoreInstanceID: id}
}

// The routing lock is the only thing ordering unlist against a concurrent
// refresh or listing write (FR-20.4). Run all three at once, round after round:
// without the lock a read-modify-write of the boards file loses another
// writer's update, so a refreshed or newly listed checkout vanishes, or the
// unlisted one comes back. With it, every outcome equals a serial order. Run
// with -race.
func TestUnlistCheckout_ConcurrentRefreshAndList_RegistryStaysConsistent(t *testing.T) {
	s, root := fixture(t), t.TempDir()
	const rounds, keepers, adds = 12, 4, 4
	var keep []ListedBoard
	for i := range keepers {
		row := concurrentBoard(i, root)
		require.NoError(t, s.ListBoardInstance(t.Context(), row))
		keep = append(keep, row)
	}
	next := keepers
	for range rounds {
		target := concurrentBoard(next, root)
		next++
		require.NoError(t, s.ListBoardInstance(t.Context(), target))
		var fresh []ListedBoard
		for range adds {
			fresh = append(fresh, concurrentBoard(next, root))
			next++
		}
		runUnlistRound(t, s, target, keep, fresh)
		keep = append(keep, fresh...)
		assertRegistryHas(t, s, keep, target)
	}
	got, err := s.DispatchBoards(t.Context())
	require.NoError(t, err)
	unlists := 0
	for _, row := range got.History {
		if row.Action == "unlist" {
			unlists++
		}
	}
	require.Equal(t, rounds, unlists, "each unlist is audited exactly once")
}

// runUnlistRound runs one unlist, a refresh of every kept row and a listing of
// every fresh row at the same instant and requires each to succeed.
func runUnlistRound(t *testing.T, s *State, target ListedBoard, keep, fresh []ListedBoard) {
	t.Helper()
	ops := []func() error{func() error { return s.UnlistCheckout(t.Context(), target.Path, time.Unix(100, 0)) }}
	for _, row := range keep {
		ops = append(ops, func() error { return s.RefreshListedBoard(t.Context(), row) })
	}
	for _, row := range fresh {
		ops = append(ops, func() error { return s.ListBoardInstance(t.Context(), row) })
	}
	errs := make([]error, len(ops))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, op := range ops {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = op()
		}()
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err, "operation %d", i)
	}
}

func assertRegistryHas(t *testing.T, s *State, want []ListedBoard, gone ListedBoard) {
	t.Helper()
	got, err := s.DispatchBoards(t.Context())
	require.NoError(t, err)
	have := map[string]ListedBoard{}
	for _, row := range got.Listed {
		have[row.Path] = row
	}
	require.NotContains(t, have, gone.Path, "unlisted checkout must stay unlisted")
	require.Len(t, have, len(want), "no listing may be lost or re-added")
	for _, row := range want {
		require.Equal(t, row, have[row.Path])
	}
}
