// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"slices"
	"sync"
	"time"
)

const (
	maxHistorySnapshots = 8
	historySnapshotAge  = 10 * time.Minute
)

// historySnapshot is the ordered result of one first history page: the keys of
// every match and the two counts. It holds no text of a decision.
type historySnapshot struct {
	tag     string
	at      DecisionPosition
	stamp   string // of the journal texts the matches and counts were read from
	made    time.Time
	keys    []pageKey
	unknown int
	waiting int
}

// after returns the keys that follow the last card already shown.
func (h historySnapshot) after(last *pageKey) []pageKey {
	if last == nil {
		return h.keys
	}
	i, found := slices.BinarySearchFunc(h.keys, *last, comparePageKeys)
	if found {
		i++
	}
	return h.keys[i:]
}

// historySnapshots keeps the latest first pages, so that a later page loads
// only the cards it shows (MTIX-219.68). It saves work and decides nothing: a
// page whose snapshot is gone, also after a restart, folds the board again at
// the same journal position and comes out the same. That holds for the counts
// and the cursor too, so a snapshot is good only while no decision text in the
// journal was replaced: they could still tell of an erased one.
type historySnapshots struct {
	mu   sync.Mutex
	held []historySnapshot // oldest first
}

func (h *historySnapshots) find(tag string, at DecisionPosition, stamp string, now time.Time) (historySnapshot, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropOld(now)
	i := slices.IndexFunc(h.held, func(s historySnapshot) bool { return s.tag == tag && s.at == at && s.stamp == stamp })
	if i < 0 {
		return historySnapshot{}, false
	}
	return h.held[i], true
}

// keep stores s in place of an earlier one for the same pages. One without a
// stamp could not be recognized as outdated and is not stored.
func (h *historySnapshots) keep(s historySnapshot) {
	if s.stamp == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropOld(s.made)
	h.held = slices.DeleteFunc(h.held, func(o historySnapshot) bool { return o.tag == s.tag && o.at == s.at })
	if len(h.held) == maxHistorySnapshots {
		h.held = slices.Delete(h.held, 0, 1)
	}
	h.held = append(h.held, s)
}

func (h *historySnapshots) dropOld(now time.Time) {
	h.held = slices.DeleteFunc(h.held, func(s historySnapshot) bool { return now.Sub(s.made) > historySnapshotAge })
}
