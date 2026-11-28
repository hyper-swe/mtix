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
		require.Equal(t, want, b.History)
		require.NoError(t, validateDispatchBoards(b))
	}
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
