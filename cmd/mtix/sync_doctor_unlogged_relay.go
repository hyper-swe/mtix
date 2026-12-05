// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// The relay half of the doctor's "tasks peers do not hold" check
// (MTIX-112.17.16.37.2, design r3 section 4 and 7 story 4). Relay publishing
// holds the events of a task whose creation is not framed before them
// (relay_owed), as push holds the events of a task the sync log has no
// creation for. The same check names the same tasks for both, with the same
// fix, except that a task authored on another machine is not re-created.

// relayHolds are the relay's owed rows the check reads: the event ids of the
// held and retired rows, and the tasks whose owed events another machine
// authored.
type relayHolds struct {
	ids     []string
	foreign map[string]bool
}

// readRelayHolds reads the relay's held and retired rows. A store that has no
// relay_owed table yet (an older schema opened read-only) has none.
func readRelayHolds(ctx context.Context, st *sqlite.Store) (relayHolds, error) {
	h := relayHolds{foreign: map[string]bool{}}
	owed, err := st.ReadRelayOwed(ctx)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return h, nil
		}
		return h, err
	}
	for _, o := range owed {
		if o.State == sqlite.RelayOwedReleasing {
			continue
		}
		h.ids = append(h.ids, o.EventID)
		if o.Foreign {
			h.foreign[o.SubjectNode] = true
		}
	}
	return h, nil
}

// addRelayHolds adds the relay's owed rows to g: its tasks (a task push also
// holds is one entry with both counts), its retired rows, and the rows whose
// task the log now creates, which the next relay tick releases.
func addRelayHolds(ctx context.Context, st *sqlite.Store, g unloggedGroups, h relayHolds) (unloggedGroups, error) {
	if len(h.ids) == 0 {
		return g, nil
	}
	states, err := readUnloggedHoldStates(ctx, st, h.ids)
	if err != nil {
		return g, err
	}
	rg := groupUnlogged(h.ids, states)
	g.retired += rg.retired
	g.relayReleased += rg.released
	for _, t := range rg.tasks {
		t.foreign = h.foreign[t.subject.NodeID]
		merged := false
		for i := range g.tasks {
			if g.tasks[i].subject.NodeID == t.subject.NodeID && g.tasks[i].subject.UID == t.subject.UID {
				g.tasks[i].events += t.events
				g.tasks[i].foreign = g.tasks[i].foreign || t.foreign
				merged = true
				break
			}
		}
		if !merged {
			g.tasks = append(g.tasks, t)
		}
	}
	return g, nil
}

// foreignFix is the fix for a task another machine authored: its creation is
// on that machine, so re-creating it here would duplicate a live task.
func foreignFix(s sqlite.UnloggedSubject) string {
	return fmt.Sprintf("for %s: the author's creation has not reached this store; it is released when it arrives "+
		"(relay clone or pull); do not re-create it here", oneLine(s.NodeID))
}

// relayReleasedReport is the detail and the fix for the relay rows whose task
// the sync log now creates: the next relay tick frames them after the creation.
func relayReleasedReport(n int) (detail, fix string) {
	return fmt.Sprintf("%d held relay events whose task the sync log now has the creation of are not framed yet; "+
			"the next relay tick releases them", n),
		"run mtix sync relay tick to release the held relay events whose task the sync log now creates"
}
