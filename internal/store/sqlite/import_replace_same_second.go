// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

// adoptionAtUpgrade reads local node l and the file's node in, the pair match
// took for one task, the way a merge reads it (MTIX-95.31.19.15, FR-15.2i):
// adopted is true when the file holds the task under its id with another uid
// that a merge would adopt, whatever the titles (a replace takes the file's
// uid too); b is the pair's same-second batch (batchOf), with the real title
// comparison. A file node without a uid, and one whose title is the only
// sign the two are one task (differentTitleNoUID), are not adoptions.
func adoptionAtUpgrade(l, in *exportNode) (b swapBatch, adopted bool) {
	b = batchOf(in.Project, in.ParentID, pairSide{l.CreatedAt, l.Title}, pairSide{in.CreatedAt, in.Title})
	adopted = in.ID == l.ID && in.UID != "" && in.UID != l.UID && !differentTitleNoUID(l, in)
	if !adopted {
		b.key = ""
	}
	return b, adopted
}

// sameSecondBatches counts, for every same-second batch, the local nodes
// markSameTaskAtUpgrade marks SameTaskAtUpgrade that swapBatch.counts names:
// the batch swapSuspect measures when DiffReplace flags a pair
// (MTIX-95.31.19.15, FR-15.2i). A local node the file holds under its own
// uid, or under another id, or without a uid, or with its title, is not a
// possible swap and counts for no batch.
func sameSecondBatches(local *ExportData, idx *replaceIndex) (map[string]int, error) {
	counts := make(map[string]int)
	for i := range local.Nodes {
		l, err := asTheMergeSeesIt(&local.Nodes[i]) // MTIX-95.31.9: no uid is a backfill uid
		if err != nil {
			return nil, err
		}
		in, other := idx.match(l)
		if other != nil || in == nil {
			continue
		}
		if b, adopted := adoptionAtUpgrade(l, in); adopted && b.counts() {
			counts[b.key]++
		}
	}
	return counts, nil
}

// markSameTaskAtUpgrade flags, with both titles, a local node l that match
// took for one task with in, the file's node under l's id, although their
// titles differ: DifferentTitleNoUID when the file's node has no uid to
// compare (differentTitleNoUID, MTIX-95.31.9: a merge takes them for
// different tasks; a local node without a uid is compared with a backfill
// uid, asTheMergeSeesIt), and SameTaskAtUpgrade when both carry uids that
// differ, so only the upgrade rule of differentIdentity made them one
// (MTIX-95.31.6). batches is sameSecondBatches of the comparison: a pair
// swapSuspect names in it is also SameSecond (MTIX-95.31.19.15).
func markSameTaskAtUpgrade(loss *NodeLoss, l, in *exportNode, batches map[string]int) {
	b, adopted := adoptionAtUpgrade(l, in)
	switch {
	case differentTitleNoUID(l, in):
		loss.DifferentTitleNoUID, loss.LocalTitle, loss.FileTitle = true, l.Title, in.Title
	case adopted && b.titlesDiffer:
		loss.SameTaskAtUpgrade, loss.LocalTitle, loss.FileTitle = true, l.Title, in.Title
		loss.SameSecond = b.flagged(batches[b.key])
	}
}

// noteSameSecondAdoption records in d.SameSecondAdopted the id of local node l
// when a replace takes the file's uid for it, the titles are equal and the
// two were created at one instant: a legacy adoption (MTIX-95.31.19.15,
// FR-15.2i). Nothing local is lost (no node field differs for the title), but
// the clones' uids for the task could not be told apart, so the auto-import
// says so. A pair whose titles differ is a loss (SameTaskAtUpgrade) and is
// not recorded here.
func (d *ReplaceDiff) noteSameSecondAdoption(l, in *exportNode) {
	if b, adopted := adoptionAtUpgrade(l, in); adopted && !b.titlesDiffer && sameInstant(l.CreatedAt, in.CreatedAt) {
		d.SameSecondAdopted = append(d.SameSecondAdopted, l.ID)
	}
}
