// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// unlockedBuildLockBound is the stated bound (MTIX-130.20.5): while one pass
// marshals, another caller takes sync.lock within this time.
const unlockedBuildLockBound = 2 * time.Second

// unlockedBuildFixtureBytes is the generated board size (not checked in).
const unlockedBuildFixtureBytes = 25 << 20

// unlockedBuildBoard writes about unlockedBuildFixtureBytes of nodes.
func unlockedBuildBoard(t *testing.T, store *sqlite.Store, bytes int) int {
	t.Helper()
	body := strings.Repeat("0123456789abcdef", 2048) // 32 KiB
	count := bytes / len(body)
	now := pendingProcessClock()
	for seq := 1; seq <= count; seq++ {
		require.NoError(t, store.CreateNode(context.Background(), &model.Node{
			ID: fmt.Sprintf("TEST-%d", seq), Project: "TEST", Seq: seq, Title: fmt.Sprintf("Large board task %d", seq),
			Description: body, Status: model.StatusOpen, Priority: model.PriorityMedium, Weight: 1,
			NodeType: model.NodeTypeEpic, CreatedAt: now, UpdatedAt: now,
		}))
	}
	return count
}

// slowMarshal is a marshal hook that reports each call and waits for release.
type slowMarshal struct {
	entered chan int
	release chan struct{}
	calls   int
	during  func(call int)
}

func newSlowMarshal() *slowMarshal {
	return &slowMarshal{entered: make(chan int, 16), release: make(chan struct{})}
}

func (m *slowMarshal) marshal(data *sqlite.ExportData) ([]byte, error) {
	m.calls++
	call := m.calls
	m.entered <- call
	<-m.release
	if m.during != nil {
		m.during(call)
	}
	return json.MarshalIndent(data, "", "  ")
}

func (m *slowMarshal) awaitEntered(t *testing.T) int {
	t.Helper()
	select {
	case call := <-m.entered:
		return call
	case <-time.After(60 * time.Second):
		t.Fatal("export pass never reached marshal")
		return 0
	}
}

// runPassAsync starts one protected automatic pass and reports its result.
func runPassAsync(svc *SyncService, dir string) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := svc.exportBoardPass(context.Background(), dir, true)
		done <- err
	}()
	return done
}

func awaitPass(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(120 * time.Second):
		t.Fatal("export pass did not finish")
	}
}

func TestExportPass_MarshalsOutsideExclusiveLock_LockTakenWithinBound(t *testing.T) {
	dir := t.TempDir()
	store := pendingProcessStore(t, dir)
	count := unlockedBuildBoard(t, store, unlockedBuildFixtureBytes)
	svc := NewSyncService(store, slog.Default(), pendingProcessClock)
	hook := newSlowMarshal()
	svc.marshalExport = hook.marshal
	released := false
	release := func() {
		if !released {
			released = true
			close(hook.release)
		}
	}
	defer release()

	done := runPassAsync(svc, dir)
	hook.awaitEntered(t)
	started := time.Now()
	lock, err := svc.acquireLockWithin(context.Background(), dir, unlockedBuildLockBound, ErrExportLockBusy, "probe")
	require.NoError(t, err, "sync.lock must be free while the pass marshals the board")
	require.Less(t, time.Since(started), unlockedBuildLockBound)
	svc.releaseLock(lock)

	release()
	awaitPass(t, done)
	raw, err := os.ReadFile(filepath.Join(dir, "tasks.json"))
	require.NoError(t, err)
	require.Greater(t, len(raw), unlockedBuildFixtureBytes)
	require.Equal(t, 1, hook.calls, "an undisturbed pass marshals once")
	require.Equal(t, count, strings.Count(string(raw), `"title": "Large board task`))
}

func TestExportPass_WriteDuringUnlockedBuild_ForcesAnotherPass(t *testing.T) {
	dir := t.TempDir()
	store := pendingProcessStore(t, dir)
	pendingProcessNode(t, store, 1)
	svc := NewSyncService(store, slog.Default(), pendingProcessClock)
	hook := newSlowMarshal()
	hook.during = func(call int) {
		if call == 1 {
			pendingProcessNode(t, store, 2)
		}
	}
	svc.marshalExport = hook.marshal
	close(hook.release)

	require.NoError(t, svc.AutoExport(context.Background(), dir))

	raw, err := os.ReadFile(filepath.Join(dir, "tasks.json"))
	require.NoError(t, err)
	require.Contains(t, string(raw), "Pending export task 2", "a write during the unlocked build must be published by the same pass")
	require.Equal(t, 2, hook.calls, "the stale build is discarded and redone")
	hash, err := os.ReadFile(filepath.Join(dir, "data", "sync.sha256"))
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("%x", sha256.Sum256(raw)), string(hash), "the hash file describes the published bytes")
}

func TestExportPass_WritesOnEveryBuild_FallsBackToLockedBuild(t *testing.T) {
	dir := t.TempDir()
	store := pendingProcessStore(t, dir)
	pendingProcessNode(t, store, 1)
	svc := NewSyncService(store, slog.Default(), pendingProcessClock)
	hook := newSlowMarshal()
	next := 1
	hook.during = func(int) {
		next++
		pendingProcessNode(t, store, next)
	}
	svc.marshalExport = hook.marshal
	close(hook.release)

	_, err := svc.exportBoardPass(context.Background(), dir, true)
	require.NoError(t, err)
	require.Equal(t, exportUnlockedAttempts+1, hook.calls, "a busy board ends in one build under the lock")

	// The write made during the locked build is not lost: the token the pass
	// recorded predates it, so the next pass publishes it.
	hook.during = nil
	require.NoError(t, svc.AutoExport(context.Background(), dir))
	raw, err := os.ReadFile(filepath.Join(dir, "tasks.json"))
	require.NoError(t, err)
	require.Contains(t, string(raw), fmt.Sprintf("Pending export task %d", next))
}

func TestExportPass_PublishedBoardReplacedDuringBuild_RebuildsBeforeRename(t *testing.T) {
	dir := t.TempDir()
	store := pendingProcessStore(t, dir)
	pendingProcessNode(t, store, 1)
	svc := NewSyncService(store, slog.Default(), pendingProcessClock)
	require.NoError(t, svc.ForceExport(context.Background(), dir))
	pendingProcessNode(t, store, 2)
	hook := newSlowMarshal()
	hook.during = func(call int) {
		if call == 1 {
			require.NoError(t, os.WriteFile(filepath.Join(dir, "tasks.json"), []byte("{\"replaced during the unlocked build\":true}"), 0o644))
		}
	}
	svc.marshalExport = hook.marshal
	close(hook.release)

	require.NoError(t, svc.ForceExport(context.Background(), dir))

	require.Equal(t, 2, hook.calls, "a replaced tasks.json invalidates the unlocked build")
	raw, err := os.ReadFile(filepath.Join(dir, "tasks.json"))
	require.NoError(t, err)
	require.Contains(t, string(raw), "Pending export task 2")
}

func TestExportPass_UnknownToken_UnlockedBuildNeverCurrent(t *testing.T) {
	dir := t.TempDir()
	store := pendingProcessStore(t, dir)
	svc := NewSyncService(store, slog.Default(), pendingProcessClock)
	require.False(t, svc.preparedIsCurrent(context.Background(), dir, &preparedExport{}),
		"an unknown token never authorizes publishing an unlocked build")
}

func TestExportPass_PassLockBusy_SkipsWithoutBuilding(t *testing.T) {
	dir := t.TempDir()
	store := pendingProcessStore(t, dir)
	pendingProcessNode(t, store, 1)
	svc := NewSyncService(store, slog.Default(), pendingProcessClock)
	calls := 0
	svc.marshalExport = func(*sqlite.ExportData) ([]byte, error) { calls++; return nil, nil }
	held, err := svc.openExportPassLock(dir)
	require.NoError(t, err)
	defer svc.releaseLock(held)

	require.NoError(t, svc.AutoExport(context.Background(), dir), "an automatic pass defers to the request when another pass is building")
	require.Zero(t, calls, "a skipped pass builds nothing")
	status, err := svc.PendingExports(context.Background(), dir)
	require.NoError(t, err)
	require.NotZero(t, status.Count, "the skipped pass leaves its request pending")

	now := time.Unix(0, 0)
	svc.retryClock = func() time.Time { return now }
	svc.retrySleep = func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }
	require.ErrorIs(t, svc.ForceExport(context.Background(), dir), ErrExportLockBusy)
	require.Zero(t, calls)
}

func TestExportPass_SyncLockBusy_SkipsBeforeBuilding(t *testing.T) {
	dir := t.TempDir()
	store := pendingProcessStore(t, dir)
	pendingProcessNode(t, store, 1)
	svc := NewSyncService(store, slog.Default(), pendingProcessClock)
	calls := 0
	svc.marshalExport = func(*sqlite.ExportData) ([]byte, error) { calls++; return nil, nil }
	held, err := svc.acquireLock(dir, lockExclusive)
	require.NoError(t, err)
	defer svc.releaseLock(held)

	require.NoError(t, svc.AutoExport(context.Background(), dir))
	require.Zero(t, calls, "a busy sync lock skips the pass before the board is marshalled")
	pass, err := svc.openExportPassLock(dir)
	require.NoError(t, err, "a skipped pass releases the pass lock")
	svc.releaseLock(pass)
}

func TestExportPass_LegacyRequestFile_BuildsUnderSyncLock(t *testing.T) {
	dir := t.TempDir()
	store := pendingProcessStore(t, dir)
	pendingProcessNode(t, store, 1)
	require.NoError(t, markPendingExport(dir))
	svc := NewSyncService(store, slog.Default(), pendingProcessClock)
	lockHeld := false
	svc.marshalExport = func(data *sqlite.ExportData) ([]byte, error) {
		lock, err := svc.acquireLock(dir, lockExclusive)
		lockHeld = err != nil
		if err == nil {
			svc.releaseLock(lock)
		}
		return json.MarshalIndent(data, "", "  ")
	}
	_, err := svc.exportWithFileLock(context.Background(), dir, true, recordExportRequest)
	require.NoError(t, err)
	require.True(t, lockHeld, "a legacy request file is migrated under the sync lock, so the build keeps it")
	requests, err := pendingExportRequests(dir)
	require.NoError(t, err)
	require.Empty(t, requests)
}
