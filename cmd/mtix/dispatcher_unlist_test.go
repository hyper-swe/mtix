// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/attach"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/oplocal"
	"github.com/hyper-swe/mtix/internal/testutil"
)

func TestIdentityDetailFix_ChangedStore_PrintsHostRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent's checkout")
	for _, tc := range []struct {
		cause string
		want  bool
	}{{attach.CauseStoreChanged, true}, {attach.CauseListingNoID, false}, {attach.CauseStoreUnreadable, false}} {
		_, fix := identityDetailFix(attach.GlueDecision{Cause: tc.cause, StoreRoot: path})
		if tc.want {
			require.Contains(t, fix, "mtix dispatcher unlist --yes "+shellQuote(path))
			require.Contains(t, fix, "mtix agent register")
		} else {
			require.NotContains(t, fix, "dispatcher unlist")
		}
	}
}

func TestDispatcherUnlist_ExplicitConsent_RemovesOnlyNamedCheckout(t *testing.T) {
	ctx := t.Context()
	st := testutil.OperatorState(t)
	target := oplocal.ListedBoard{Key: "11111111-1111-4111-8111-111111111111", Path: t.TempDir(), StoreInstanceID: "11111111-1111-4111-8111-111111111111"}
	other := target
	other.Path = t.TempDir()
	for _, row := range []oplocal.ListedBoard{target, other} {
		require.NoError(t, st.ListBoardInstance(ctx, row))
	}
	require.NoError(t, st.WriteJSON("listed-boards", []oplocal.ListedBoard{target, other}))
	audit := oplocal.EnrollmentAudit{Path: target.Path, Action: "enroll", Mode: "yes", Source: "test", At: time.Unix(1, 0)}
	require.NoError(t, st.SetEnrollment(ctx, &oplocal.EnrolledBoard{Path: target.Path, BoardID: target.Key, StoreInstanceID: target.StoreInstanceID}, audit))
	before, err := st.DispatchBoards(ctx)
	require.NoError(t, err)
	changed := target
	changed.StoreInstanceID = "33333333-3333-4333-8333-333333333333"
	require.Error(t, st.ListBoardInstance(ctx, changed))
	for _, args := range [][]string{{target.Path}, {"--yes=false", target.Path}, {"--yes"}, {"--yes", "."}, {"--yes", target.Path, other.Path}} {
		require.Error(t, runUnlistTestCommand(t, args))
		got, readErr := st.DispatchBoards(ctx)
		require.NoError(t, readErr)
		require.Equal(t, before, got)
	}
	require.NoError(t, runUnlistTestCommand(t, []string{"--yes", target.Path}))
	// A second run matches no listing: it is refused, naming the path and the literal-key rule.
	again := runUnlistTestCommand(t, []string{"--yes", target.Path})
	require.ErrorIs(t, again, model.ErrNotFound)
	require.ErrorContains(t, again, target.Path)
	require.ErrorContains(t, again, "compared literally")
	got, err := st.DispatchBoards(ctx)
	require.NoError(t, err)
	require.Equal(t, []oplocal.ListedBoard{other}, got.Listed)
	require.Empty(t, got.Enrolled)
	require.Len(t, got.History, len(before.History)+2, "the enrollment removal and the listing removal are both audited")
	require.Equal(t, before.History, got.History[:len(before.History)])
	for i, action := range []string{"unenroll", "unlist"} {
		last := got.History[len(before.History)+i]
		require.Equal(t, action, last.Action)
		require.Equal(t, target.Path, last.Path)
		require.Equal(t, "yes", last.Mode)
		require.Equal(t, "dispatcher unlist", last.Source)
		require.False(t, last.At.IsZero())
	}
	require.NoError(t, st.ListBoardInstance(ctx, changed))
}

// Removing a listing that has no enrollment is audited as an unlist, and a
// path that is not the listed key (a symlinked spelling) is refused unchanged.
func TestDispatcherUnlist_ListingOnly_AuditsUnlistAndRefusesNonPhysicalSpelling(t *testing.T) {
	ctx := t.Context()
	st := testutil.OperatorState(t)
	physical, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	alias := filepath.Join(t.TempDir(), "alias")
	require.NoError(t, os.Symlink(physical, alias))
	row := oplocal.ListedBoard{Key: "11111111-1111-4111-8111-111111111111", Path: physical, StoreInstanceID: "11111111-1111-4111-8111-111111111111"}
	require.NoError(t, st.ListBoardInstance(ctx, row))
	before, err := st.DispatchBoards(ctx)
	require.NoError(t, err)
	refused := runUnlistTestCommand(t, []string{"--yes", alias})
	require.ErrorIs(t, refused, model.ErrNotFound)
	require.ErrorContains(t, refused, alias)
	got, err := st.DispatchBoards(ctx)
	require.NoError(t, err)
	require.Equal(t, before, got)
	require.NoError(t, runUnlistTestCommand(t, []string{"--yes", physical}))
	got, err = st.DispatchBoards(ctx)
	require.NoError(t, err)
	require.Empty(t, got.Listed)
	require.Len(t, got.History, 1)
	require.Equal(t, "unlist", got.History[0].Action)
	require.Equal(t, physical, got.History[0].Path)
}

func runUnlistTestCommand(t *testing.T, args []string) error {
	t.Helper()
	root := newRootCmd()
	cmd, rest, err := root.Find([]string{"dispatcher", "unlist"})
	require.NoError(t, err)
	require.Empty(t, rest)
	require.Equal(t, "mtix dispatcher unlist", cmd.CommandPath())
	require.True(t, skipsStoreInit(cmd))
	root.SetArgs(append([]string{"dispatcher", "unlist"}, args...))
	return root.ExecuteContext(t.Context())
}

func TestDispatcherUnlist_ListingFormats_AllowFreshRegistration(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "current"
		if legacy {
			name = "legacy"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st := testutil.OperatorState(t)
			row := oplocal.ListedBoard{Key: "11111111-1111-4111-8111-111111111111", Path: t.TempDir()}
			if legacy {
				require.NoError(t, st.WriteJSON("listed-boards", []oplocal.ListedBoard{row}))
			} else {
				row.StoreInstanceID = row.Key
				require.NoError(t, st.ListBoardInstance(ctx, row))
			}
			require.NoError(t, runUnlistTestCommand(t, []string{"--yes", row.Path}))
			rows, err := st.ListedBoards(ctx)
			require.NoError(t, err)
			require.Empty(t, rows)
			row.Key = "22222222-2222-4222-8222-222222222222"
			row.StoreInstanceID = row.Key
			require.NoError(t, st.ListBoardInstance(ctx, row))
		})
	}
}

// A repository queue observed by an already-running session-start cannot undo unlisting.
func TestDispatcherUnlist_StaleGlueDecision_QueuedListRemainsPending(t *testing.T) {
	st := testutil.OperatorState(t)
	root := listedBoardCheckout(t, st)
	t.Chdir(root)
	decision := productionGluePredicate(t.Context())
	require.True(t, decision.Act)
	row := forgedRow(t, decision.BoardKey, root)
	row.Kind = "list"
	enqueueRow(t, root, row)
	require.NoError(t, st.WriteJSON("boards", oplocal.DispatchBoards{}))
	drainErr := productionGlueDrain(t.Context(), decision)
	rows, err := st.ListedBoards(t.Context())
	require.NoError(t, err)
	require.Empty(t, rows)
	require.Error(t, drainErr)
	require.Len(t, pendingRows(t, root), 1)
}

func TestDispatcherUnlist_MissingConsent_RefusesBeforeOpeningState(t *testing.T) {
	path := t.TempDir()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{path}, "--yes"},
		{[]string{"--yes=false", path}, "--yes"},
		// The command's own message, not the one oplocal.UnlistCheckout would give: the check runs before operator state is resolved.
		{[]string{"--yes", "."}, "use the clean absolute checkout path printed by doctor"},
		{[]string{"--yes", path + string(filepath.Separator) + ".."}, "use the clean absolute checkout path printed by doctor"},
		{[]string{"--yes"}, "arg(s)"},
		{[]string{"--yes", path, path}, "arg(s)"},
	} {
		require.ErrorContains(t, runUnlistTestCommand(t, tc.args), tc.want)
	}
}
