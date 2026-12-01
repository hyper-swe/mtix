// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"fmt"
	"strings"
	"time"
)

// minSwapBatch is how many pairs of one same-second batch, each holding
// another title in the file, make the clones' numbering of the batch a
// possible swap: one task cannot swap with itself (MTIX-95.31.19.15).
const minSwapBatch = 2

// sameSecondBatchKey names the batch of same-second siblings a pair that
// differentIdentity took for one task belongs to (MTIX-95.31.19.15, FR-7.8):
// the project, the parent the pair sits under and the instant both copies
// were created in. ok is false when either time is missing or the two
// differ, so the pair has no batch. Two clones that upgraded from before
// uids were shared each backfilled their own uids, and created_at has second
// precision, so a decompose's siblings share the key. A caller counts, per
// key, the pairs swapBatch.counts names (the batchSize of swapSuspect).
func sameSecondBatchKey(project, parentID, localCreated, fileCreated string) (key string, ok bool) {
	if localCreated == "" || fileCreated == "" || !sameInstant(localCreated, fileCreated) {
		return "", false
	}
	instant := fileCreated
	if t, err := time.Parse(time.RFC3339Nano, fileCreated); err == nil {
		instant = t.UTC().Format(time.RFC3339Nano)
	}
	return project + "\x00" + parentID + "\x00" + instant, true
}

// swapSuspect is the one same-second rule (MTIX-95.31.19.15, FR-7.8, FR-15.2i;
// founder decision Q11, policy R1): a pair that differentIdentity takes for
// one task, whose two titles differ (titlesDiffer), and that shares its
// creation instant and parent with at least one other such pair (batchSize
// counts the pairs of its batch swapBatch.counts names, itself included), may
// be two clones' different numbering of the siblings, so adopting the file's
// uid would overwrite one task with another. The merge then needs --confirm,
// and the replace refusal says why. A pair with one title is taken for the
// same task (a swap of equal titles is the same to every node field), and a
// pair alone in its instant is a retitled task, adopted as before. Title
// decides only refuse or adopt at node level; it is never proof of history.
// ImportReconcile's plan, the staged plan, planUIDAdoptions and the FR-15.2i
// comparison all reach it through swapBatch.
func swapSuspect(titlesDiffer bool, batchSize int) bool {
	return titlesDiffer && batchSize >= minSwapBatch
}

// pairSide is one copy of a task a same-second rule looks at: when it was
// created and what it is titled.
type pairSide struct{ createdAt, title string }

// swapBatch is what the one same-second rule derives from a pair that
// differentIdentity takes for one task (MTIX-95.31.19.15): the pair's batch
// (key, empty when it has none) and whether its two titles differ. ImportReconcile's
// plan, the staged plan and DiffReplace all build it with batchOf and read
// it through counts and flagged, so no caller keeps its own copy of the key
// or of the title term.
type swapBatch struct {
	key          string
	titlesDiffer bool
}

// batchOf derives the swapBatch of a pair: the task of project under parentID
// as the local and the file's copy hold it.
func batchOf(project, parentID string, local, file pairSide) swapBatch {
	key, _ := sameSecondBatchKey(project, parentID, local.createdAt, file.createdAt)
	return swapBatch{key: key, titlesDiffer: local.title != file.title}
}

// counts reports whether the pair counts toward the size of its batch: it has
// one and its titles differ. The founder's narrowing of R1 (refuse a title
// difference in any batch of two or more, whatever the titles of the others)
// is this one line: return b.key != "".
func (b swapBatch) counts() bool { return b.key != "" && b.titlesDiffer }

// flagged reports whether the pair is a possible swap, given size, the
// number of pairs of its batch that count (swapSuspect).
func (b swapBatch) flagged(size int) bool { return b.key != "" && swapSuspect(b.titlesDiffer, size) }

// sameSecondPair is one adoption swapSuspect flagged: the id both copies hold
// and the two titles.
type sameSecondPair struct{ id, localTitle, fileTitle string }

// maxSwapPairsNamed bounds how many flagged pairs the refusal names.
const maxSwapPairsNamed = 20

// refuseSameSecondSwaps returns ErrImportConfirmationRequired, before
// anything is written, naming every flagged pair with both titles and the
// fix: copy the local task, then merge with --confirm (MTIX-95.31.19.15).
// No pair returns nil.
func refuseSameSecondSwaps(pairs []sameSecondPair) error {
	return refuseUnconfirmed(0, pairs)
}

// refuseUnconfirmed returns ErrImportConfirmationRequired, before anything
// is written, for what a merge cannot do without confirmation: renumber
// renumbers local tasks (MTIX-95.31.4) and adopt the flagged pairs of
// same-second siblings (MTIX-95.31.19.15). A merge that needs both says both,
// so one --confirm is never given for a swap the error did not name. Neither
// returns nil.
func refuseUnconfirmed(renumbers int, pairs []sameSecondPair) error {
	var parts []string
	if renumbers > 0 {
		parts = append(parts, fmt.Sprintf("%d local node(s) would be renumbered because the file holds a different "+
			"task under their id; review the report and re-run with confirmation", renumbers))
	}
	if len(pairs) > 0 {
		parts = append(parts, swapRefusalText(pairs))
	}
	if len(parts) == 0 {
		return nil
	}
	return fmt.Errorf("%s: %w", strings.Join(parts, "; and "), ErrImportConfirmationRequired)
}

// swapRefusalText says that the flagged pairs are possible swaps, names each
// with both titles (at most maxSwapPairsNamed, then a count) and gives the fix.
func swapRefusalText(pairs []sameSecondPair) string {
	named := make([]string, 0, min(len(pairs), maxSwapPairsNamed)+1)
	for i, p := range pairs {
		if i == maxSwapPairsNamed {
			named = append(named, fmt.Sprintf("and %d more", len(pairs)-maxSwapPairsNamed))
			break
		}
		named = append(named, fmt.Sprintf("%s (local %q, file %q)", p.id, p.localTitle, p.fileTitle))
	}
	return fmt.Sprintf("%d task(s) were created in the same second as another task whose uid also differs from the "+
		"file's, and the file holds another title under their id (%s): the two clones may have numbered the same-second "+
		"siblings differently, and the merge would overwrite the local task with the file's; to keep a local task, "+
		"copy it first (mtix show <id>, then mtix create with its title and description), then re-run with --confirm",
		len(pairs), strings.Join(named, "; "))
}
