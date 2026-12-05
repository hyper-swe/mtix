// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// Release runs of owed relay rows (MTIX-112.17.16.37.2, FR-21 §6.2): every
// run starts a fresh segment, whatever an earlier run left open, and an event
// is never released ahead of a creation that is itself still owed.

// TestPublisher_SecondReleaseRunWithLowerSeq_StartsFreshSegmentAndRestartDoesNotDiverge:
// a child task's creation is logged after its edit, and both wait for their
// root. The creation is released by one run and the edit by the next; the
// second run holds a lower journal seq than the first, so appending it into
// the first run's segment would put that segment out of journal order and the
// next start's tail check would halt publication.
func TestPublisher_SecondReleaseRunWithLowerSeq_StartsFreshSegmentAndRestartDoesNotDiverge(t *testing.T) {
	r := newRig(t)
	x := r.task(t, "PROJ-1", "")
	root := r.task(t, "PROJ-2", "")
	child := r.task(t, "PROJ-2.1", "PROJ-2")
	edits := r.edit(t, "PROJ-2.1", "edit a")
	relogChild := r.unlog(t, "PROJ-2.1")
	relogRoot := r.unlog(t, "PROJ-2")
	relogChild() // the child's creation arrives after its edit
	p := r.restart(t, r.config())
	r.converge(t, p)
	require.Equal(t, []string{x}, r.publishedEvents(t), "the child and its edit wait for their root")

	relogRoot()
	r.converge(t, p)
	m := r.medium(t)
	require.Len(t, m.find(root), 1, "the root is on the medium once")
	require.Len(t, m.find(child), 1, "the child's creation is on the medium once")
	require.Len(t, m.find(edits[0]), 1, "the edit is on the medium once")
	require.Less(t, m.find(root)[0].flat, m.find(child)[0].flat, "the root goes out before the child")
	require.Less(t, m.find(child)[0].flat, m.find(edits[0])[0].flat, "the child's creation goes out before its edit")
	require.NotEqual(t, m.find(child)[0].segment, m.find(edits[0])[0].segment,
		"each release run starts a fresh segment")

	next := r.restart(t, r.config())
	_, err := next.PublishPending(context.Background())
	require.NoError(t, err, "restart after two release runs")
	require.False(t, next.Diverged(), "the newest segment is in journal order")
}

// TestPublisher_EditWhoseCreationIsOwedUnderAncestor_NotReleasedUntilCreationIsFramed:
// the creation of the edited task is logged after the edit (a higher seq, at
// or below the cursor) and is itself held under an owed ancestor. The edit
// must not be released on the strength of a creation that is not framed: both
// wait while the ancestor is owed, and once the ancestor is framed the
// creation goes out first and the edit after it, each run in its own segment.
func TestPublisher_EditWhoseCreationIsOwedUnderAncestor_NotReleasedUntilCreationIsFramed(t *testing.T) {
	tests := []struct {
		name  string
		edits int
	}{
		{"one edit", 1},
		{"two edits", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			root := r.task(t, "PROJ-1", "")
			child := r.task(t, "PROJ-1.1", "PROJ-1")
			var edits []string
			for i := 0; i < tt.edits; i++ {
				edits = append(edits, r.edit(t, "PROJ-1.1", "edit "+string(rune('a'+i)))...)
			}
			relogChild := r.unlog(t, "PROJ-1.1")
			relogRoot := r.unlog(t, "PROJ-1")
			relogChild() // the creation is logged after the edits, under a root that is not
			p := r.restart(t, r.config())
			r.converge(t, p)
			r.requireAbsent(t, append([]string{root, child}, edits...),
				"the creation of the edited task is itself owed under an ancestor")

			relogRoot()
			r.converge(t, p)
			m := r.medium(t)
			require.Len(t, m.find(child), 1, "the creation is on the medium once")
			for _, e := range edits {
				require.Len(t, m.find(e), 1, "edit %s is on the medium once", e)
				require.Greater(t, m.find(e)[0].flat, m.find(child)[0].flat, "the creation goes out before the edit")
				require.NotEqual(t, m.find(child)[0].segment, m.find(e)[0].segment,
					"the edit's release run starts a fresh segment")
			}
			next := r.restart(t, r.config())
			r.converge(t, next)
			require.False(t, next.Diverged(), "the newest segment is in journal order")
		})
	}
}
