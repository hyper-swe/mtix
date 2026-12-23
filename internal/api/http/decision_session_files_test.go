// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package http

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/testutil/hostguard"
)

func testSessionFiles(t *testing.T) *DecisionSessions {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	store, err := NewDecisionSessions(t.TempDir())
	require.NoError(t, err)
	return store
}

func TestDecisionSessionEpochAcrossHandles(t *testing.T) {
	store := testSessionFiles(t)
	peer, err := NewDecisionSessions(store.board)
	require.NoError(t, err)
	require.NoError(t, store.Revoke())
	const n = 12
	var group sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		group.Go(func() {
			errs <- []*DecisionSessions{store, peer}[i%2].Revoke()
		})
	}
	group.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.NoError(t, store.locked(false, func(_ *os.Root, state *sessionState) error {
		require.Equal(t, uint64(n+1), state.Epoch)
		return nil
	}))
	require.NoError(t, peer.Revoke())
}

func TestDecisionSessionFileBoundary(t *testing.T) {
	for _, fault := range []string{"directory", "mode", "symlink", "link", "missing", "broken", "rollback"} {
		t.Run(fault, func(t *testing.T) {
			store := testSessionFiles(t)
			require.NoError(t, store.Revoke())
			path := filepath.Join(store.dir, store.key+".json")
			saved, err := os.ReadFile(path)
			require.NoError(t, err)
			require.NoError(t, store.Revoke())
			switch fault {
			case "directory":
				require.NoError(t, os.Chmod(store.dir, 0o755))
			case "mode":
				require.NoError(t, os.Chmod(path, 0o644))
			case "symlink":
				require.NoError(t, os.Rename(path, path+".old"))
				require.NoError(t, os.Symlink(path+".old", path))
			case "link":
				require.NoError(t, os.Link(path, path+".other"))
			case "missing":
				require.NoError(t, os.Remove(path))
			case "broken":
				require.NoError(t, os.WriteFile(path, []byte("{"), 0o600))
			case "rollback":
				require.NoError(t, os.WriteFile(path, saved, 0o600))
			}
			called := false
			err = store.locked(false, func(_ *os.Root, _ *sessionState) error {
				called = true
				return errors.New("unexpected callback")
			})
			require.Error(t, err)
			require.False(t, called)
		})
	}
}

func TestSessionStateRequiresEveryField(t *testing.T) {
	store := testSessionFiles(t)
	require.NoError(t, store.locked(true, func(_ *os.Root, state *sessionState) error {
		require.Zero(t, state.Epoch)
		return nil
	}))
	path := filepath.Join(store.dir, store.key+".json")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &fields))
	for name, value := range fields {
		for _, missing := range []bool{false, true} {
			fields[name] = json.RawMessage("null")
			if missing {
				delete(fields, name)
			}
			damaged, encodeErr := json.Marshal(fields)
			require.NoError(t, encodeErr)
			require.NoError(t, os.WriteFile(path, damaged, 0o600))
			rejectFreshState(t, store)
			fields[name] = value
		}
	}
	require.NoError(t, os.WriteFile(path, raw, 0o600))
	require.NoError(t, store.Revoke())
}

func rejectFreshState(t *testing.T, store *DecisionSessions) {
	t.Helper()
	reader, err := NewDecisionSessions(store.board)
	require.NoError(t, err)
	require.Error(t, reader.locked(false, func(_ *os.Root, _ *sessionState) error {
		t.Fatal("accepted inconsistent session files")
		return nil
	}))
}

func TestSessionStateCanonicalDirectory(t *testing.T) {
	store := testSessionFiles(t)
	link := filepath.Join(t.TempDir(), "alias")
	require.NoError(t, os.Symlink(store.board, link))
	other, err := NewDecisionSessions(link)
	require.NoError(t, err)
	require.Equal(t, store.key, other.key)
	require.NoError(t, store.Revoke())
	require.NoError(t, other.Revoke())
	require.Equal(t, uint64(2), other.floor)
}

func TestSessionStateInterruptedPair(t *testing.T) {
	for _, suffix := range []string{".epoch", ".json"} {
		store := testSessionFiles(t)
		require.NoError(t, store.Revoke())
		path := filepath.Join(store.dir, store.key+suffix)
		old, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NoError(t, store.Revoke())
		require.NoError(t, os.WriteFile(path, old, 0o600))
		rejectFreshState(t, store)
		require.NoError(t, os.Remove(path))
		rejectFreshState(t, store)
	}
}

func TestSessionStateOwnerExit(t *testing.T) {
	if board := os.Getenv("MTIX_TEST_SESSION_LOCK_BOARD"); board != "" {
		store, err := NewDecisionSessions(board)
		require.NoError(t, err)
		require.NoError(t, store.locked(false, func(_ *os.Root, _ *sessionState) error {
			_, writeErr := os.Stdout.WriteString("locked")
			require.NoError(t, writeErr)
			_, readErr := io.ReadAll(os.Stdin)
			require.NoError(t, readErr)
			os.Exit(0)
			return nil
		}))
		return
	}
	store := testSessionFiles(t)
	require.NoError(t, store.Revoke())
	exe, err := os.Executable()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, exe, "-test.run=^TestSessionStateOwnerExit$")
	child.Env = append(hostguard.Environ(), "MTIX_TEST_SESSION_LOCK_BOARD="+store.board)
	out, err := child.StdoutPipe()
	require.NoError(t, err)
	in, err := child.StdinPipe()
	require.NoError(t, err)
	require.NoError(t, child.Start())
	defer func() { _ = in.Close() }()
	buf := make([]byte, 6)
	_, err = io.ReadFull(out, buf)
	require.NoError(t, err)
	require.Equal(t, "locked", string(buf))
	checkSessionLockHeld(t, store)
	done := make(chan error, 1)
	go func() { done <- store.Revoke() }()
	require.NoError(t, in.Close())
	require.NoError(t, child.Wait())
	select {
	case err = <-done:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("lock not released after owner exit")
	}
	require.Equal(t, uint64(2), store.floor)
}

func TestSessionStateInterruptedPublication(t *testing.T) {
	for _, stage := range []string{"write", "sync", "rename", "witness"} {
		store := testSessionFiles(t)
		require.NoError(t, store.Revoke())
		store.beforePublish = func(at string) error {
			if at == stage {
				return errors.New("write interrupted")
			}
			return nil
		}
		require.Error(t, store.Revoke())
		matches, err := filepath.Glob(filepath.Join(store.dir, ".pending-*"))
		require.NoError(t, err)
		require.Empty(t, matches)
		if stage == "witness" {
			rejectFreshState(t, store)
		}
	}
}

func checkSessionLockHeld(t *testing.T, store *DecisionSessions) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(store.dir, store.key+".lock"), os.O_RDWR, 0)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	require.ErrorIs(t, err, unix.EWOULDBLOCK)
}

func TestSessionCheckoutCaseAliases(t *testing.T) {
	parent := t.TempDir()
	a, b := filepath.Join(parent, "Checkout"), filepath.Join(parent, "checkout")
	require.NoError(t, os.Mkdir(a, 0o700))
	require.NoError(t, os.MkdirAll(b, 0o700))
	left, err := os.Stat(a)
	require.NoError(t, err)
	right, err := os.Stat(b)
	require.NoError(t, err)
	one, err := NewDecisionSessions(a)
	require.NoError(t, err)
	two, err := NewDecisionSessions(b)
	require.NoError(t, err)
	require.Equal(t, os.SameFile(left, right), one.key == two.key)
}

func TestSessionUnknownFormatPreserved(t *testing.T) {
	store := testSessionFiles(t)
	require.NoError(t, store.Revoke())
	path := filepath.Join(store.dir, store.key+".json")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	future := append(raw[:len(raw)-1], []byte(`,"Later":true}`)...)
	require.NoError(t, os.WriteFile(path, future, 0o600))
	require.ErrorContains(t, store.Revoke(), "invalid or unsupported decision session format")
	s := newDecisionServer(t, "127.0.0.1", nil)
	t.Cleanup(s.wsHub.Close)
	_, err = s.PublishDecisionInstance(store)
	require.ErrorIs(t, err, errSessionFormat)
	_, _, err = store.Discover(t.Context())
	require.ErrorIs(t, err, errSessionStore)
	require.True(t, store.detached && store.held == nil)
	fresh, err := NewDecisionSessions(store.board)
	require.NoError(t, err)
	_, _, err = fresh.Discover(t.Context())
	require.ErrorIs(t, err, errSessionFormat)
	files, err := filepath.Glob(filepath.Join(store.dir, "*.serve"))
	require.NoError(t, err)
	require.Empty(t, files)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, string(future), string(got))
}

func TestSessionUnsupportedInstancePreserved(t *testing.T) {
	store := testSessionFiles(t)
	s := newDecisionServer(t, "127.0.0.1", nil)
	t.Cleanup(s.wsHub.Close)
	stop, err := s.PublishDecisionInstance(store)
	require.NoError(t, err)
	defer func() { require.NoError(t, stop()) }()
	path := filepath.Join(store.dir, s.decisionInstance.record.name())
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	future := append(raw[:len(raw)-1], []byte(`,"Later":true}`)...)
	require.NoError(t, os.WriteFile(path, future, 0600))
	_, _, err = store.Discover(t.Context())
	require.ErrorIs(t, err, errSessionFormat)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.True(t, string(got) == string(future))
}

func TestSessionReplacementDirectory(t *testing.T) {
	old := testSessionFiles(t)
	require.NoError(t, old.Revoke())
	moved := filepath.Join(t.TempDir(), "old")
	require.NoError(t, os.Rename(old.board, moved))
	require.NoError(t, os.Mkdir(old.board, 0700))
	fresh, err := NewDecisionSessions(old.board)
	require.NoError(t, err)
	require.NotEqual(t, old.key, fresh.key)
	require.NoError(t, fresh.locked(true, func(_ *os.Root, state *sessionState) error {
		require.NotEqual(t, old.generation, state.Generation)
		require.Empty(t, state.TokenHash)
		require.Empty(t, state.Instance)
		require.Zero(t, state.Epoch)
		return nil
	}))
	require.Error(t, old.Revoke())
	require.NoError(t, os.Rename(old.board, filepath.Join(t.TempDir(), "new")))
	require.NoError(t, os.Rename(moved, old.board))
	require.Error(t, old.Revoke())
	reopened, err := NewDecisionSessions(old.board)
	require.NoError(t, err)
	require.NoError(t, reopened.locked(false, func(_ *os.Root, state *sessionState) error {
		require.Equal(t, uint64(1), state.Epoch)
		require.Empty(t, state.TokenHash)
		return nil
	}))
}

func TestSessionIdleHandleReadsReturnedEpoch(t *testing.T) {
	store := testSessionFiles(t)
	sessionServer(t, store)
	moved := filepath.Join(t.TempDir(), "moved")
	require.NoError(t, os.Rename(store.board, moved))
	peer, err := NewDecisionSessions(moved)
	require.NoError(t, err)
	require.NoError(t, peer.Revoke())
	require.NoError(t, os.Rename(moved, store.board))
	require.NoError(t, store.locked(false, func(_ *os.Root, state *sessionState) error {
		require.Equal(t, uint64(1), state.Epoch)
		require.Empty(t, state.Owner)
		return nil
	}))
}
