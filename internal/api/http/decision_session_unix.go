// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package http

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func privateSessionNode(info os.FileInfo, directory bool) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || uint64(stat.Uid) != uint64(os.Geteuid()) {
		return false
	}
	if directory {
		return info.Mode() == os.ModeDir|0o700
	}
	return stat.Nlink == 1 && info.Mode() == 0o600
}

func openSessionRoot(path string, create bool) (*os.Root, error) {
	root, err := os.OpenRoot("/")
	if err != nil {
		return nil, errSessionStore
	}
	parts := strings.Split(strings.TrimPrefix(filepath.Clean(path), "/"), "/")
	for i, part := range parts {
		next, openErr := sessionSubdir(root, part, i >= len(parts)-2, create && i >= len(parts)-4)
		if closeErr := root.Close(); openErr != nil || closeErr != nil {
			if next != nil {
				return nil, errors.Join(errSessionStore, next.Close())
			}
			return nil, errSessionStore
		}
		root = next
	}
	return root, nil
}

func sessionSubdir(root *os.Root, name string, private, create bool) (*os.Root, error) {
	if create {
		if err := root.Mkdir(name, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, errSessionStore
		}
	}
	info, err := root.Lstat(name)
	if err != nil || !sessionDirectoryOK(info, private) {
		return nil, errSessionStore
	}
	next, err := root.OpenRoot(name)
	if err != nil {
		return nil, errSessionStore
	}
	opened, err := next.Stat(".")
	if err != nil || !os.SameFile(info, opened) || !sessionDirectoryOK(opened, private) {
		return nil, errors.Join(errSessionStore, next.Close())
	}
	return next, nil
}

func sessionFile(root *os.Root, name string, flags int) (*os.File, error) {
	before, err := root.Lstat(name)
	if err == nil && !privateSessionNode(before, false) {
		return nil, errSessionStore
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, errSessionStore
	}
	f, err := root.OpenFile(name, flags|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !privateSessionNode(info, false) || (before != nil && !os.SameFile(before, info)) {
		return nil, errors.Join(errSessionStore, f.Close())
	}
	return f, nil
}

func sessionLock(root *os.Root, name string, create bool) (*os.File, error) {
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE
	}
	f, err := sessionFile(root, name, flags)
	if err != nil {
		return nil, errSessionStore
	}
	conn, err := f.SyscallConn()
	if err != nil {
		return nil, errors.Join(errSessionStore, f.Close())
	}
	var failure error
	err = conn.Control(func(fd uintptr) {
		// File descriptors are non-negative platform integers.
		if fd > uintptr(^uint(0)>>1) {
			failure = errSessionStore
			return
		}
		failure = unix.Flock(int(fd), unix.LOCK_EX|unix.LOCK_NB)
	})
	if errors.Is(failure, unix.EWOULDBLOCK) {
		if closeErr := f.Close(); closeErr != nil {
			return nil, errSessionStore
		}
		return nil, errSessionBusy
	}
	held, statErr := f.Stat()
	current, lookupErr := root.Lstat(name)
	if err != nil || failure != nil || statErr != nil || lookupErr != nil || !os.SameFile(held, current) || !privateSessionNode(current, false) {
		return nil, errors.Join(errSessionStore, f.Close())
	}
	return f, nil
}

func sessionDirectoryOK(info os.FileInfo, private bool) bool {
	if !info.IsDir() {
		return false
	}
	if private {
		return privateSessionNode(info, true)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || (stat.Uid != 0 && uint64(stat.Uid) != uint64(os.Geteuid())) {
		return false
	}
	return info.Mode().Perm()&0o022 == 0 || info.Mode()&os.ModeSticky != 0
}

// Device and inode have the same identity semantics as os.SameFile on Unix.
func sessionBoardKey(info os.FileInfo) string {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return sessionHash(fmt.Sprintf("%d:%d", stat.Dev, stat.Ino))
}
