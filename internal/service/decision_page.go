// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const (
	defaultDecisionPage = 50
	maxDecisionPage     = 200
)

// pageKey orders cards by raised_at descending, unknown last, then id ascending.
type pageKey struct {
	ms int64 // -1 when raised_at is unknown
	id string
}

func keyOf(id string) pageKey {
	if ms, ok := decisionEventMillis(id); ok {
		return pageKey{ms, id}
	}
	return pageKey{-1, id}
}

func (a pageKey) before(b pageKey) bool {
	if a.ms != b.ms {
		return a.ms > b.ms
	}
	return a.id < b.id
}

// filterTag binds a cursor to the normalised filter and the viewer.
func filterTag(viewer string, f DecisionFilter) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{viewer, f.Addressee, f.Asker, f.Category, f.State, strconv.FormatInt(f.Since.UnixMilli(), 10), f.Key}, "\x00")))
	return fmt.Sprintf("%x", sum[:8])
}

func makeCursor(tag string, k pageKey) string {
	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("v1|%s|%d|%s", tag, k.ms, k.id)))
}

func parseCursor(cursor, tag string) (*pageKey, error) {
	if cursor == "" {
		return nil, nil //nolint:nilnil // first page
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	parts := strings.SplitN(string(raw), "|", 4)
	if err != nil || len(parts) != 4 || parts[0] != "v1" || parts[1] != tag {
		return nil, decisionFail(DecisionInvalidInput, "start again without a cursor", "cursor does not match this filter and viewer")
	}
	ms, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return nil, decisionFail(DecisionInvalidInput, "start again without a cursor", "cursor is malformed")
	}
	return &pageKey{ms, parts[3]}, nil
}

// List returns one page of cards, newest first. The cursor and the filter are
// bound to the viewer; an empty viewer omits the per-viewer flags.
func (s *DecisionService) List(ctx context.Context, viewer string, f DecisionFilter) (DecisionPage, error) {
	if err := s.checkDecisionRead(ctx); err != nil {
		return DecisionPage{}, err
	}
	if f.History {
		return s.listHistory(ctx, viewer, f)
	}
	limit := pageLimit(f.Limit)
	tag := filterTag(viewer, f)
	after, err := parseCursor(f.Cursor, tag)
	if err != nil {
		return DecisionPage{}, err
	}
	ids, err := s.store.ListDecisionIDs(ctx, f)
	if err != nil {
		return DecisionPage{}, fmt.Errorf("list decisions: %w", err)
	}
	slices.SortFunc(ids, compareDecisionIDs)
	page := DecisionPage{}
	for _, id := range ids {
		if skipBeforePage(keyOf(id), after, f) {
			continue
		}
		l, lerr := s.loadByID(ctx, id)
		if lerr != nil {
			return DecisionPage{}, lerr
		}
		if !l.matches(f) {
			continue
		}
		if len(page.Views) == limit {
			page.Next = makeCursor(tag, keyOf(page.Views[limit-1].ID))
			break
		}
		page.Views = append(page.Views, s.view(l, viewer))
	}
	return page, nil
}

// matches applies the filters that need the loaded card. They run before the
// page is cut, so a match is never lost on a later page.
func (l loaded) matches(f DecisionFilter) bool {
	if f.State != "" && string(l.card.State) != f.State {
		return false
	}
	req := l.req.Payload.DecisionRequest
	return f.Key == "" || (req != nil && req.Key == f.Key)
}

// pageLimit applies the default and the maximum page size.
func pageLimit(requested int) int {
	if requested <= 0 {
		requested = defaultDecisionPage
	}
	return min(requested, maxDecisionPage)
}

// compareDecisionIDs orders ids newest first (raised_at descending, id ascending).
func compareDecisionIDs(a, b string) int {
	return comparePageKeys(keyOf(a), keyOf(b))
}

func comparePageKeys(a, b pageKey) int {
	switch {
	case a.before(b):
		return -1
	case b.before(a):
		return 1
	}
	return 0
}

// skipBeforePage reports a key the cursor has already passed or that is older
// than the since filter (an unparseable id has ms < 0 and never matches since).
func skipBeforePage(k pageKey, after *pageKey, f DecisionFilter) bool {
	if after != nil && !after.before(k) {
		return true
	}
	return !f.Since.IsZero() && (k.ms < 0 || k.ms < f.Since.UnixMilli())
}
