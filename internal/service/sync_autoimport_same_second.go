// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"fmt"
	"strings"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// upgradeLossText renders a local task the file holds under another uid
// assigned at upgrade, with another title (MTIX-95.31.6): `treated as the
// same task (uid assigned at upgrade) (local "Mine", file "Theirs")`, and,
// when the task was created in the same second as another task the file
// holds under another uid, that the clones may have numbered the siblings
// differently (MTIX-95.31.19.15, FR-15.2i).
func upgradeLossText(l *sqlite.NodeLoss) string {
	text := fmt.Sprintf("treated as the same task (uid assigned at upgrade) (local %q, file %q)",
		l.LocalTitle, l.FileTitle)
	if l.SameSecond {
		text += "; created in the same second as another task the file holds under another uid, so the " +
			"clones may have numbered these siblings differently"
	}
	return text
}

// noticeSameSecondAdopted prints one line for each task whose uid an
// auto-import took from the board at an equal creation instant and with an
// equal title (MTIX-95.31.19.15, FR-7.8, FR-15.2i): a same-second legacy
// adoption, where two clones that upgraded from before uids were shared each
// assigned their own uid to the siblings of one decompose. Nothing local is
// lost, but the clones' uids for the task could not be told apart.
func (s *SyncService) noticeSameSecondAdopted(diff *sqlite.ReplaceDiff) {
	for _, id := range diff.SameSecondAdopted {
		fmt.Fprintf(s.notices, "mtix: %s took the board's uid in a same-second legacy adoption: both clones "+
			"assigned their own uid to the tasks created in that second, the titles match, so the local task was "+
			"kept as the same task\n", id)
	}
}

// sameSecondSwaps returns the ids of the local tasks the file holds under
// another uid assigned at upgrade, with another title, in a batch of tasks
// created in the same second (MTIX-95.31.19.15), every one of them, even
// those lossList counts without naming.
func sameSecondSwaps(losses []sqlite.NodeLoss) []string {
	var ids []string
	for i := range losses {
		if losses[i].SameSecond {
			ids = append(ids, losses[i].NodeID)
		}
	}
	return ids
}

// sameSecondNote is the merge option's note on the tasks ids that sit in a
// same-second batch with another title (MTIX-95.31.19.15, FR-7.8): the merge
// refuses them until it is rerun with --confirm, because the clones may have
// numbered the siblings differently and adopting the file's uid would
// overwrite the local task with another; the way to keep a local task is to
// copy it first.
func sameSecondNote(ids []string) string {
	return "                                               a task created in the same second as another task under " +
		"another uid, here " + strings.Join(ids, ", ") + ", is refused by the merge until you rerun it with " +
		"--confirm: the clones may have numbered those siblings differently, and the merge would overwrite the " +
		"local task with the file's; to keep a local task, copy it to a new task first (mtix show <id>, then mtix " +
		"create with its title and description)\n"
}
