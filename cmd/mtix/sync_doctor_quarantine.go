// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// quarantineCheckName is the name of the doctor's quarantine check.
const quarantineCheckName = "quarantined events"

// quarantineInspectCmd is the read-only command that lists the
// quarantine; the doctor's detail and the docs print it.
const quarantineInspectCmd = "mtix sync quarantine list"

// appendQuarantineCheck adds the doctor's "quarantined events" check
// (MTIX-95.11). It is local only and fails like the other local checks
// when there is no local store.
func appendQuarantineCheck(ctx context.Context, r DoctorReport, st *sqlite.Store) DoctorReport {
	if st == nil {
		return appendCheck(r, quarantineCheckName, false, "local store not initialized")
	}
	ok, detail := checkQuarantinedEvents(ctx, st)
	check := DoctorCheck{Name: quarantineCheckName, Pass: ok, Detail: detail}
	if !ok && strings.Contains(detail, quarantineInspectCmd) {
		fix, err := quarantineAcknowledgementFix(ctx, st, app.jsonOutput)
		if err != nil {
			check.Detail += "; " + err.Error()
		} else {
			check.Fix = fix
			switch {
			case fix == "":
			case strings.Contains(detail, pulledOrphanCount):
				check.Fix = pulledOrphanFirst + fix
			case strings.Contains(detail, cloneOrphanAction()):
				check.Fix = cloneOrphanFirst + fix
			}
		}
	}
	// MTIX-268: records relay ingest skipped get their own row beside this one.
	return appendRelayQuarantineCheck(ctx, appendDoctorCheck(r, check), st)
}

// checkQuarantinedEvents passes when no unacknowledged pulled event remains.
// Acknowledged events are still retained and unapplied, and their count is shown.
// Read errors and every unresolved quarantine remain failures.
func checkQuarantinedEvents(ctx context.Context, st *sqlite.Store) (bool, string) {
	counts, err := st.CountQuarantineAcknowledgements(ctx)
	if err != nil {
		return false, err.Error()
	}
	if counts.Total == 0 {
		return true, "ok"
	}
	if counts.Unacknowledged == 0 {
		return true, fmt.Sprintf("%d acknowledged pulled events retained, not applied; 0 unacknowledged", counts.Acknowledged)
	}
	return quarantineFailureDetail(ctx, st, counts)
}

func quarantineFailureDetail(ctx context.Context, st *sqlite.Store, counts sqlite.QuarantineCounts) (bool, string) {
	detail := fmt.Sprintf(
		"%d pulled events quarantined, not applied; retried on every pull, so run 'mtix sync pull' first. If they remain, list them with their reasons: %s",
		counts.Total, quarantineInspectCmd)
	if counts.Acknowledged > 0 {
		detail += fmt.Sprintf("; %d acknowledged, %d unacknowledged", counts.Acknowledged, counts.Unacknowledged)
	}
	held, err := uidHeldReasonQuarantined(ctx, st)
	if err != nil {
		return false, detail + " (" + err.Error() + ")"
	}
	if held {
		detail += heldUIDAction
	}
	invalid, err := st.CountQuarantinedInvalidIDs(ctx)
	if err != nil {
		return false, detail + " (" + err.Error() + ")"
	}
	if invalid > 0 {
		detail += fmt.Sprintf(" (%d of them for an invalid node id)", invalid) + invalidIDQuarantineAction
	}
	orphans, err := st.CountQuarantinedCloneOrphans(ctx)
	if err != nil {
		return false, detail + " (" + err.Error() + ")"
	}
	if orphans > 0 {
		detail += fmt.Sprintf(" (%d of them clone orphans)", orphans) + cloneOrphanAction()
	}
	pulled, err := countPulledOrphans(ctx, st)
	if err != nil {
		return false, detail + " (" + err.Error() + ")"
	}
	if pulled > 0 {
		detail += fmt.Sprintf(" (%d %s)", pulled, pulledOrphanCount)
		if orphans > 0 {
			detail += pulledLikeCloneAction
		} else {
			detail += pulledOrphanAction()
		}
	}
	return false, detail
}

// pulledOrphanCount names, after their number, the pulled events that need a
// task missing here and that no clone marked (MTIX-112.17.16.54).
const pulledOrphanCount = "of them pulled events that need a task missing here"

// pulledOrphanFirst starts the fix of a quarantine that holds such events: the
// acknowledgement comes last, as for a clone orphan.
const pulledOrphanFirst = "for an event that needs a task missing here, only after the replica that made the task was checked and, if needed, " +
	"repaired (see the detail): "

// pulledLikeCloneAction points the pulled events to the steps already printed
// for the clone orphans.
const pulledLikeCloneAction = ": take the same steps for them as for a clone orphan; such a reason contains 'not found', " +
	"'FOREIGN KEY constraint failed' or 'depends on a quarantined create'"

// pulledOrphanAction is the doctor's next step for pulled events that need a
// task missing here (MTIX-112.17.16.54). The causes and the steps are those of
// a clone orphan (cloneOrphanAction); only the reasons read differently.
func pulledOrphanAction() string {
	return ". For a reason that contains 'not found', 'FOREIGN KEY constraint failed' or 'depends on a quarantined create':" +
		" the hub holds an event that needs a task" + orphanSteps("this replica", "depends on a quarantined create")
}

// cloneOrphanFirst starts the fix of a quarantine that holds clone orphans: the
// acknowledgement comes last (MTIX-112.17.16.30).
const cloneOrphanFirst = "for a clone orphan, only after the replica that made the task was checked and, if needed, " +
	"repaired (see the detail): "

// cloneOrphanAction is the doctor's next step for events 'mtix sync clone'
// quarantined with the reason 'clone origin: orphaned dependent event' (node
// not found, or held behind a quarantined creation) (MTIX-95.37.1): the hub
// holds an event that needs a task this clone never created. Either a client
// before 0.5.4 pushed it under a number the hub had renumbered, or the task was
// never sent, because the replica that made it has no creation of it in its
// sync log (MTIX-112.17.16.30). The event does not say which: both leave a
// number, and perhaps a uid, that nothing here has. A missing task is also no
// proof that it was never sent: its creation may be late, or be quarantined here
// itself because its parent is the task that was never sent. The route deletes
// the old task, so the text has the operator push and pull first, then take the
// topmost missing task, and only then gives its owner the commands push prints
// there (unloggedRoute). The old event can never carry the re-created task,
// which has a new uid, so it is acknowledged, last. Retrying cannot apply it
// while the task is absent; pull applies it if the creation arrives.
func cloneOrphanAction() string {
	return ". For a reason starting 'clone origin: orphaned dependent event': the hub holds an event that needs a task" +
		orphanSteps("this clone", "held behind a quarantined creation")
}

// orphanSteps is the part of the next step that a clone and a pull share
// (MTIX-112.17.16.54): the causes, then the steps in their fixed order. here
// names this replica; behind is the text of the stored reason of an event that
// waits for a quarantined creation.
func orphanSteps(here, behind string) string {
	route := unloggedRoute(sqlite.UnloggedSubject{NodeID: "<task>", ParentID: "<its parent, if it has one>"})
	return " " + here + " does not have (its own task, its parent or, for a link, its target). There are two causes, and " + here +
		" cannot tell them apart: a client before 0.5.4 pushed the event under a number the hub renumbered, or the task was" +
		" never sent because the replica that made it has no creation of it in its sync log. First run mtix sync push on the" +
		" replica that made the task and mtix sync pull here, and look again with 'mtix sync quarantine list --json': a creation" +
		" that was only late is applied then. For an event that is still there, take the topmost missing task: when the event is" +
		" a creation, that is the parent of its task; when its reason contains '" + behind + "', take the" +
		" creation the reason names by its event id: the missing task is the parent of the task of that creation, which can be" +
		" another task than the one of the event; in both cases it is the parent above it if that one is missing too;" +
		" a task below it may have been sent, so do not start with that one." +
		" Have the number of the topmost missing task looked up on that replica, and compare the title it has there with the" +
		" tasks here. If that replica has no such task, or " + here + " has it under another number, nothing is to be repaired." +
		" Only if that replica has it and " + here + " still does not: on that replica, " + route +
		"; then run mtix sync push there and mtix sync pull here. Only after that, accept each event as unapplied here with" +
		" 'mtix sync quarantine acknowledge --handle <handle> --reason <why>' (the fix field prints it); it stays retained, and" +
		" a later pull still applies it if its task appears"
}

// heldUIDAction is the doctor's next step for a pulled create quarantined
// with the reason 'uid "<u>" is held by local task <id>' (MTIX-95.31.8).
const heldUIDAction = ". For a reason 'uid \"<u>\" is held by local task <id>': run 'mtix show <id>' and compare it with the" +
	" quarantined event. A uid names one task (ADR-003); no mtix command resolves this in this version (MTIX-95.31.8.1), so escalate to the project maintainer" +
	" with the uid, the task id and the event id, and the local task is never deleted; see the admin skill," +
	" 'Quarantined Pulled Events: uid held by a local task'"

// uidHeldReasonQuarantined reports whether any quarantined event carries the
// uid-held reason.
func uidHeldReasonQuarantined(ctx context.Context, st *sqlite.Store) (bool, error) {
	var after *sqlite.QuarantineKey
	for {
		page, err := st.QuarantinePage(ctx, after, 500)
		if err != nil {
			return false, fmt.Errorf("read quarantine reasons: %w", err)
		}
		if len(page) == 0 {
			return false, nil
		}
		for _, q := range page {
			if strings.Contains(q.Reason, "is held by local task") {
				return true, nil
			}
		}
		last := page[len(page)-1]
		after = &sqlite.QuarantineKey{Lamport: last.Lamport, EventID: last.EventID}
	}
}
