// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package oplocal

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

func TestDispatchBoards_UnlistCheckout_RetainsOtherListingsAndAudit(t *testing.T) {
	target := ListedBoard{Key: "11111111-1111-4111-8111-111111111111", Path: filepath.Join(t.TempDir(), "first")}
	target.StoreInstanceID = target.Key
	other := target
	other.Path = filepath.Join(t.TempDir(), "second")
	entry := EnrolledBoard{Path: other.Path, BoardID: other.Key, StoreInstanceID: other.StoreInstanceID}
	now := time.Unix(100, 0).UTC()
	audit := EnrollmentAudit{Path: other.Path, Action: "enroll", Mode: "yes", Source: "operator", At: now}
	for _, enrolled := range []bool{false, true} {
		b := DispatchBoards{Listed: []ListedBoard{target, other}, Enrolled: []EnrolledBoard{entry}, History: []EnrollmentAudit{audit}}
		if enrolled {
			old := entry
			old.Path = target.Path
			b.Enrolled = append(b.Enrolled, old)
		}
		require.True(t, b.unlistCheckout(target.Path, now))
		require.False(t, b.unlistCheckout(target.Path, now))
		require.Equal(t, []ListedBoard{other}, b.Listed)
		require.Equal(t, []EnrolledBoard{entry}, b.Enrolled)
		want := []EnrollmentAudit{audit}
		if enrolled {
			want = append(want, EnrollmentAudit{Path: target.Path, Action: "unenroll", Mode: "yes", Source: "dispatcher unlist", At: now})
		}
		// A listing-only removal is audited too (FR-20.4): the boards file shows the operator accepted it.
		want = append(want, EnrollmentAudit{Path: target.Path, Action: "unlist", Mode: "yes", Source: "dispatcher unlist", At: now})
		require.Equal(t, want, b.History)
		require.NoError(t, validateDispatchBoards(b))
	}
}

// An unlist that matches no listing is an explicit not-found that names the
// literal-key rule, leaves the registry untouched and records no audit.
func TestUnlistCheckout_UnlistedPath_ReturnsNotFoundAndLeavesRegistry(t *testing.T) {
	s := fixture(t)
	row := ListedBoard{Key: "11111111-1111-4111-8111-111111111111", Path: filepath.Join(t.TempDir(), "listed")}
	row.StoreInstanceID = row.Key
	require.NoError(t, s.ListBoardInstance(t.Context(), row))
	before, err := s.DispatchBoards(t.Context())
	require.NoError(t, err)
	err = s.UnlistCheckout(t.Context(), filepath.Join(t.TempDir(), "other"), time.Unix(5, 0))
	require.ErrorIs(t, err, model.ErrNotFound)
	require.ErrorContains(t, err, "compared literally")
	require.ErrorContains(t, err, "physical")
	after, err := s.DispatchBoards(t.Context())
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.NoError(t, s.UnlistCheckout(t.Context(), row.Path, time.Unix(6, 0)))
	require.ErrorIs(t, s.UnlistCheckout(t.Context(), row.Path, time.Unix(7, 0)), model.ErrNotFound)
}

// A listing-only removal (no enrollment) is audited and the audit survives validation and a re-read.
func TestUnlistCheckout_ListingOnly_AppendsUnlistAudit(t *testing.T) {
	s := fixture(t)
	row := ListedBoard{Key: "11111111-1111-4111-8111-111111111111", Path: filepath.Join(t.TempDir(), "listed")}
	row.StoreInstanceID = row.Key
	require.NoError(t, s.ListBoardInstance(t.Context(), row))
	at := time.Unix(9, 0).UTC()
	require.NoError(t, s.UnlistCheckout(t.Context(), row.Path, at))
	got, err := s.DispatchBoards(t.Context())
	require.NoError(t, err)
	require.Empty(t, got.Listed)
	require.Equal(t, []EnrollmentAudit{{Path: row.Path, Action: "unlist", Mode: "yes", Source: "dispatcher unlist", At: at}}, got.History)
}

// After unlisting, repository-driven refreshes can neither add nor replace a binding.
func TestDispatchBoards_RefreshAfterUnlist_RequiresExistingMatchingInstance(t *testing.T) {
	row := ListedBoard{Path: t.TempDir(), Key: "11111111-1111-4111-8111-111111111111"}
	row.StoreInstanceID = row.Key
	rekey := row
	rekey.Key = "22222222-2222-4222-8222-222222222222"
	replacement := rekey
	replacement.StoreInstanceID = replacement.Key
	var b DispatchBoards
	require.ErrorIs(t, b.applyListing(row, false), model.ErrNotFound)
	require.Empty(t, b.Listed)
	require.NoError(t, b.applyListing(row, true))
	require.NoError(t, b.applyListing(rekey, false))
	require.ErrorIs(t, b.applyListing(replacement, false), model.ErrConflict)
	require.Equal(t, []ListedBoard{rekey}, b.Listed)
}
