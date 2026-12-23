// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

var errSessionBusy = errors.New("decision session store busy")
var errSessionFormat = errors.New("invalid or unsupported decision session format")

var errSessionStore = errors.New("decision session store unavailable")

// DecisionSessions holds the operator-local state for one checkout.
type DecisionSessions struct {
	board, dir, key string
	beforePublish   func(string) error
	mu              sync.Mutex
	held            *os.File
	closing         atomic.Bool
	detached        bool
	floor           uint64
	generation      string
}

// NewDecisionSessions names the checkout by its absolute metadata directory.
func NewDecisionSessions(board string) (*DecisionSessions, error) {
	if runtime.GOOS == "windows" {
		return nil, errors.New("web answering is not available on Windows yet, use mtix decisions answer")
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) || !filepath.IsAbs(board) {
		return nil, errSessionStore
	}
	board, err = filepath.EvalSymlinks(board)
	if err != nil {
		return nil, errSessionStore
	}
	info, err := os.Stat(board)
	if err != nil || !info.IsDir() {
		return nil, errSessionStore
	}
	key := sessionBoardKey(info)
	if key == "" {
		return nil, errSessionStore
	}
	return &DecisionSessions{board: board, key: key,
		dir: filepath.Join(home, ".config", "mtix", "decisions", "sessions")}, nil
}

func sessionHash(s string) string {
	digest := sha256.Sum256([]byte(s))
	return hex.EncodeToString(digest[:])
}

func randomSessionValue() string {
	var raw [32]byte
	_, _ = rand.Read(raw[:])
	return base64.RawURLEncoding.EncodeToString(raw[:])
}

type sessionState struct {
	Generation          string
	Epoch               uint64
	Owner               string
	TokenHash, Instance string
	Issued, Expires     time.Time
}

// Revoke invalidates the pending link and every live session on this board.
func (s *DecisionSessions) Revoke() error {
	return s.locked(true, func(root *os.Root, state *sessionState) error {
		if state.Epoch == ^uint64(0) {
			return errSessionStore
		}
		*state = sessionState{Generation: state.Generation, Epoch: state.Epoch + 1}
		return s.save(root, state)
	})
}

// Serialize the entire operation, not just the read, across all serve processes.
func (s *DecisionSessions) locked(create bool, run func(*os.Root, *sessionState) error) (err error) {
	return s.lockedContext(context.Background(), create, run)
}

func (s *DecisionSessions) lockedContext(ctx context.Context, create bool, run func(*os.Root, *sessionState) error) error {
	if s.closing.Load() {
		return errSessionStore
	}
	return s.waitDirectory(ctx, create, func(root *os.Root) error {
		if s.closing.Load() || !s.sameBoard() {
			s.detached = true
			return errSessionStore
		}
		state, err := s.readState(root, create)
		if err != nil {
			return err
		}
		return run(root, &state)
	})
}

// Only shutdown may remove its own registration without reading session state.
func (s *DecisionSessions) withDirectoryLock(create bool, run func(*os.Root) error) (err error) {
	return s.waitDirectory(context.Background(), create, run)
}

func (s *DecisionSessions) waitDirectory(parent context.Context, create bool, run func(*os.Root) error) error {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if s.mu.TryLock() {
			err := s.tryDirectory(ctx, create, run)
			if err != errSessionBusy {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return errSessionBusy
		case <-ticker.C:
		}
	}
	return errSessionBusy
}

func (s *DecisionSessions) tryDirectory(ctx context.Context, create bool, run func(*os.Root) error) (err error) {
	defer s.mu.Unlock()
	root, err := openSessionRoot(s.dir, create)
	if err != nil {
		return errSessionStore
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()
	lock, err := sessionLock(root, s.key+".lock", create)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close(), s.checkPublish("closed")) }()
	if ctx.Err() != nil {
		return errSessionBusy
	}
	return run(root)
}

// A separate generation and epoch witness prevents a missing or older handoff
// record from restoring a previously revoked session. Disagreement fails closed.
// This cannot detect joint restoration of both files by their owner, who
// can already answer directly from the command line.
func (s *DecisionSessions) readState(root *os.Root, create bool) (sessionState, error) {
	var state sessionState
	raw, err := readSessionFile(root, s.key+".json")
	witness, checkErr := readSessionFile(root, s.key+".epoch")
	if create && s.generation == "" && errors.Is(err, os.ErrNotExist) && errors.Is(checkErr, os.ErrNotExist) {
		state.Generation = randomSessionValue()
		return state, s.save(root, &state)
	}
	if err != nil || checkErr != nil {
		return sessionState{}, errSessionStore
	}
	if !completeRecord(raw, &state) ||
		state.Generation == "" || string(witness) != state.stamp() || state.Epoch < s.floor ||
		(s.generation != "" && state.Generation != s.generation) {
		return sessionState{}, errSessionFormat
	}
	s.floor, s.generation = state.Epoch, state.Generation
	return state, nil
}

// Only accept the exact encoding we publish: omitted, null, duplicate and
// unknown fields must not silently become valid zero values.
func completeRecord(raw []byte, dst any) bool {
	if json.Unmarshal(raw, dst) != nil {
		return false
	}
	encoded, err := json.Marshal(dst)
	return err == nil && bytes.Equal(raw, encoded)
}

func (state sessionState) stamp() string {
	return state.Generation + ":" + strconv.FormatUint(state.Epoch, 10)
}

const maxSessionRecord = 8192

func (s *DecisionSessions) save(root *os.Root, state *sessionState) error {
	raw, err := json.Marshal(state)
	if err != nil || len(raw) > maxSessionRecord {
		return errSessionStore
	}
	if err := s.replaceSessionFile(root, s.key+".json", raw); err != nil {
		return errSessionStore
	}
	if state.Generation != s.generation || state.Epoch != s.floor {
		if s.checkPublish("witness") != nil {
			return errSessionStore
		}
		if err := s.replaceSessionFile(root, s.key+".epoch", []byte(state.stamp())); err != nil {
			return errSessionStore
		}
	}
	s.floor, s.generation = state.Epoch, state.Generation
	return nil
}

func readSessionFile(root *os.Root, name string) (data []byte, err error) {
	f, err := sessionFile(root, name, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	data, err = io.ReadAll(io.LimitReader(f, maxSessionRecord+1))
	if err != nil || len(data) > maxSessionRecord {
		return nil, errSessionStore
	}
	return data, nil
}

func (s *DecisionSessions) checkPublish(stage string) error {
	if s.beforePublish == nil {
		return nil
	}
	return s.beforePublish(stage)
}

// Publication and cleanup assume the owner does not replace entries behind
// the lock in this private directory. The same owner can already answer by CLI.
func (s *DecisionSessions) replaceSessionFile(root *os.Root, name string, data []byte) (err error) {
	tmp := ".pending-" + randomSessionValue()
	f, err := sessionFile(root, tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return errSessionStore
	}
	published := false
	defer func() {
		if !published {
			err = errors.Join(err, root.Remove(tmp))
		}
	}()
	writeErr := s.writeTemporary(f, data)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil || s.checkPublish("rename") != nil {
		return errSessionStore
	}
	if renameErr := root.Rename(tmp, name); renameErr != nil {
		return errSessionStore
	}
	published = true
	dir, err := root.Open(".")
	if err != nil {
		return errSessionStore
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func (s *DecisionSessions) writeTemporary(f *os.File, data []byte) error {
	if s.checkPublish("write") != nil {
		return errSessionStore
	}
	if _, err := f.Write(data); err != nil || s.checkPublish("sync") != nil {
		return errSessionStore
	}
	return f.Sync()
}

// Browser answers require one machine, one local view of the checkout and
// one operator store. Concurrent views with different device numbers are not
// supported. Stop all servers before moving or remounting the checkout.
// A different directory at this path is another board with its own revocation
// state. This compares current identities, not the history of mount changes:
// a directory can disappear and return between checks without an observable error.
func (s *DecisionSessions) sameBoard() bool {
	info, err := os.Stat(s.board)
	if s.detached || err != nil || !info.IsDir() || sessionBoardKey(info) != s.key {
		return false
	}
	if s.held == nil {
		return true
	} // Command, not a running server.
	held, err := s.held.Stat()
	return err == nil && os.SameFile(held, info)
}

func (s *DecisionSessions) holdBoard() error {
	if !s.mu.TryLock() {
		return errSessionBusy
	}
	defer s.mu.Unlock()
	if s.closing.Load() || s.detached || s.held != nil {
		return errSessionStore
	}
	f, err := os.Open(s.board)
	if err != nil {
		s.detached = true
		return errSessionStore
	}
	s.held = f
	return nil
}

func (s *DecisionSessions) retireBoard() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.detached = true
	if s.held == nil {
		return errSessionStore
	}
	err := s.held.Close()
	s.held = nil
	if err != nil {
		return errSessionStore
	}
	return nil
}

// A running operation retains the directory until it releases the mutex.
// Stop rejects new admissions immediately, even when cleanup must finish later.
func (s *DecisionSessions) stopInstance(name string, held *os.File) error {
	s.closing.Store(true)
	done := make(chan error, 1)
	go func() {
		closeErr := s.retireBoard()
		if name != "" {
			closeErr = errors.Join(closeErr, s.withDirectoryLock(false, func(root *os.Root) error { return root.Remove(name) }))
		}
		if held != nil {
			closeErr = errors.Join(closeErr, held.Close())
		}
		done <- closeErr
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		return errors.Join(errSessionBusy, ErrDecisionCleanupPending)
	}
}
