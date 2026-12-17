// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"github.com/hyper-swe/mtix/internal/store/postgres/transport"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// What a clone tells the operator about an event of a task that was never sent
// (MTIX-112.17.16.30). Quarantining the event and completing the clone is older
// (MTIX-95.37.1, MTIX-112.17.16.38).

// lineNaming returns the line of out that names the event e.
func lineNaming(t *testing.T, out string, e *model.SyncEvent) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, format.EventID(e.EventID)) {
			return line
		}
	}
	t.Fatalf("no line names %s in:\n%s", format.EventID(e.EventID), out)
	return ""
}

// TestCloneLoop_LinkDepWithMissingEnd_ReportNamesTheMissingEnd: the report says
// "its task" only when the link's own task is missing, and names the target
// when the target is.
func TestCloneLoop_LinkDepWithMissingEnd_ReportNamesTheMissingEnd(t *testing.T) {
	want := map[string]string{
		"target missing": `: its target "TEST-2" does not exist in this clone;`,
		"source missing": ": its task does not exist in this clone;",
		"both missing":   `: its task and its target "TEST-2" do not exist in this clone;`,
	}
	for _, tt := range linkDepMissingEnds {
		t.Run(tt.name, func(t *testing.T) {
			initTestApp(t)
			from, target, link := linkDepEvents(t)
			events := append(append([]*model.SyncEvent{}, tt.keep(from, target)...), link)
			var stderr bytes.Buffer

			_, _, err := cloneLoop(context.Background(), &stderr, &fakeLateHub{pullEvents: events},
				app.store, transport.PullCursor{}, 10)

			require.NoError(t, err)
			require.NotEmpty(t, want[tt.name], "every row has an expected text")
			require.Contains(t, lineNaming(t, stderr.String(), link), want[tt.name])
		})
	}
}

// TestCloneCompleteLine_Orphans_DoesNotClaimTheEventsOwnTask: the count covers
// links whose own task exists.
func TestCloneCompleteLine_Orphans_DoesNotClaimTheEventsOwnTask(t *testing.T) {
	got := cloneCompleteLine(3, 1, 2)
	require.Contains(t, got, "2 orphaned events quarantined (a task each needs does not exist here)")
	require.NotContains(t, got, "their task")
}

// TestDoctorQuarantine_CloneOrphan_BothCausesThenAcknowledgeLast: the detail
// names both causes and says the clone cannot tell them apart. Its steps come in
// a fixed order: push and pull, the topmost missing task, the cases with nothing
// to repair, the commands push prints for a never-sent task word for word, the
// acknowledgement. The commands end in a delete, so a task that was sent must be
// ruled out before them. The fix field says too that the acknowledgement is last.
func TestDoctorQuarantine_CloneOrphan_BothCausesThenAcknowledgeLast(t *testing.T) {
	initTestApp(t)
	ctx := context.Background()
	from, _, link := linkDepEvents(t)
	require.NoError(t, applyBatch(ctx, testIngest(nil), app.store, []*model.SyncEvent{from, link}))

	check := findCheck(t, appendQuarantineCheck(ctx, DoctorReport{OverallPass: true}, app.store), quarantineCheckName)

	require.False(t, check.Pass)
	require.Contains(t, check.Detail, "a number the hub renumbered")
	require.Contains(t, check.Detail, "never sent")
	require.Contains(t, check.Detail, "cannot tell them apart")
	subject := sqlite.UnloggedSubject{NodeID: "<task>", ParentID: "<its parent, if it has one>"}
	route := unloggedRoute(subject)
	require.True(t, strings.HasPrefix(unloggedFix(subject), route), "the route is the one push prints")
	last := -1
	for _, step := range []string{
		"First run mtix sync push on the replica that made the task and mtix sync pull here, and look again",
		"take the topmost missing task: when the event is a creation, that is the parent of its task",
		"when its reason contains 'held behind a quarantined creation', take the creation the reason names by its event id: " +
			"the missing task is the parent of the task of that creation",
		"a task below it may have been sent, so do not start with that one",
		"If that replica has no such task, or this clone has it under another number, nothing is to be repaired",
		"Only if that replica has it and this clone still does not: on that replica, " + route,
		"mtix sync quarantine acknowledge",
	} {
		at := strings.Index(check.Detail, step)
		require.Greater(t, at, last, "missing or out of order: %q in %s", step, check.Detail)
		last = at
	}
	require.NotContains(t, check.Detail, "are never sent", "the hub already has these events")
	require.True(t, strings.HasPrefix(check.Fix, "for a clone orphan, only after"), check.Fix)
	require.Contains(t, check.Fix, "mtix sync quarantine acknowledge --handle "+service.QuarantineHandle(link.EventID))
}

// TestDoctorQuarantine_NoCloneOrphan_FixUnchanged: an event a pull quarantined
// for another reason than a missing task is no orphan and gets neither the route
// nor the changed fix.
func TestDoctorQuarantine_NoCloneOrphan_FixUnchanged(t *testing.T) {
	initTestApp(t)
	ctx := context.Background()
	from, target, link := linkDepEvents(t)
	link.Payload = []byte(`{"depends_on_node_id":"TEST-2","dep_type":7}`)
	_, err := applyPullBatch(ctx, testIngest(nil), app.store, quarantineSourcePull, []*model.SyncEvent{from, target, link})
	require.NoError(t, err)
	require.Len(t, quarantined(t), 1)

	check := findCheck(t, appendQuarantineCheck(ctx, DoctorReport{OverallPass: true}, app.store), quarantineCheckName)

	require.False(t, check.Pass)
	require.NotContains(t, check.Detail, "never sent")
	require.NotContains(t, check.Fix, "clone orphan")
}
