// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"slices"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// The values of IntegrityReport.Status that mtix gives. Any other value is the
// text of PRAGMA integrity_check, or of the failed read, for a damaged database
// (MTIX-368).
const (
	// VerifyStatusOK means proven: every node compared, no difference found.
	VerifyStatusOK = "ok"
	// VerifyStatusMismatch means a hash differs or a uid is shared.
	VerifyStatusMismatch = "mismatch"
	// VerifyStatusNotChecked means no mismatch was found, but at least one node
	// has no stored hash, so nothing is known about its content.
	VerifyStatusNotChecked = "not_checked"
)

// IntegrityReport is the one answer of verify, for `mtix verify` and for
// POST /api/v1/admin/verify (FR-3.7, FR-6.3, MTIX-368). Both print this struct,
// so its JSON names are the contract of both. No field is ever null: one that
// does not apply is left out (CheckVerifyJSON).
type IntegrityReport struct {
	// ID is the node asked for, absent for the whole board.
	ID string `json:"id,omitempty"`
	// Status is one of the values above, or SQLite's text for a damaged database.
	Status string `json:"status"`
	// Verified is true for VerifyStatusOK only.
	Verified bool `json:"verified"`
	// IntegrityOK is the result of PRAGMA integrity_check, and false when a read
	// failed because the file is damaged. It is absent for one node that was read,
	// because the PRAGMA is not run then.
	IntegrityOK *bool `json:"integrity_check,omitempty"`
	TotalNodes  int   `json:"total_nodes"`
	// Mismatches and NoHash are never null.
	Mismatches []string `json:"mismatches"`
	NoHash     []string `json:"no_hash"`
	// ContentHash is the stored hash of the node asked for, "" if it has none. It
	// is absent for the board and when damage ended the check.
	ContentHash *string `json:"content_hash,omitempty"`
	// UIDUniqueOK is false for a shared uid, and when that could not be checked.
	UIDUniqueOK bool   `json:"uid_unique_ok"`
	UIDReport   string `json:"uid_unique_recovery,omitempty"`
	// Unfinished says why a damaged database could not be read to the end.
	Unfinished string `json:"unfinished,omitempty"`
}

// Damaged reports whether integrity_check or a failed read found damage.
func (r *IntegrityReport) Damaged() bool { return r.IntegrityOK != nil && !*r.IntegrityOK }

// verdict returns the status that the findings in r give. Damage comes first,
// then a mismatch, then a missing hash; only what is left is proven. damage is
// SQLite's text, the status of a damaged database.
func (r *IntegrityReport) verdict(damage string) string {
	switch {
	case r.Damaged():
		return damage
	case len(r.Mismatches) > 0 || !r.UIDUniqueOK:
		return VerifyStatusMismatch
	case len(r.NoHash) > 0:
		return VerifyStatusNotChecked
	default:
		return VerifyStatusOK
	}
}

// Consistent reports whether r is a report that Verify can give: its verdict
// is the one of its findings, and each finding fits the others and what was
// asked for. A reader of a report that another process made asks this before it
// passes on the verdict, a good or a bad one (MTIX-368).
func (r *IntegrityReport) Consistent() bool {
	return r.Status == r.verdict(r.Status) &&
		r.Verified == (r.Status == VerifyStatusOK) &&
		r.UIDUniqueOK == (r.UIDReport == "" && r.Unfinished == "") &&
		(r.UIDReport == "" || r.Unfinished == "") &&
		r.damageFits() && r.scopeFits() && r.listsFit()
}

// damageFits: a damaged database has SQLite's text as status, and only its
// check can end early.
func (r *IntegrityReport) damageFits() bool {
	if !r.Damaged() {
		return r.Unfinished == ""
	}
	switch r.Status {
	case "", VerifyStatusOK, VerifyStatusMismatch, VerifyStatusNotChecked:
		return false
	default:
		return true
	}
}

// scopeFits: a board has the result of integrity_check and no content_hash.
// One node has its stored hash, and integrity_check only when damage ended the
// read, which leaves no hash.
func (r *IntegrityReport) scopeFits() bool {
	switch {
	case r.ID == "":
		return r.IntegrityOK != nil && r.ContentHash == nil
	case r.Damaged():
		return r.Unfinished != "" && r.ContentHash == nil
	case r.IntegrityOK != nil || r.ContentHash == nil || r.TotalNodes != 1:
		return false
	default:
		// With a mismatch the hash can be empty too: labels that are no list.
		return len(r.Mismatches) > 0 || (*r.ContentHash == "") == (len(r.NoHash) > 0)
	}
}

// listsFit: each listed node was counted, so there are not more of them than
// total_nodes, and for one node only that one can be listed. A sound board puts
// a node in one list, once; a damaged index can give a row twice.
func (r *IntegrityReport) listsFit() bool {
	listed := slices.Concat(r.Mismatches, r.NoHash)
	seen := make(map[string]bool, len(listed))
	for _, id := range listed {
		if id == "" || (r.ID != "" && id != r.ID) {
			return false
		}
		if seen[id] && !r.Damaged() {
			return false
		}
		seen[id] = true
	}
	return len(listed) <= r.TotalNodes
}

// Verify checks the whole board for an empty id, or that one node: content
// hashes, shared uids and, for the board, PRAGMA integrity_check (FR-3.7,
// FR-6.3, MTIX-368). An error means there is no answer; a finding is no error.
func (svc *AdminService) Verify(ctx context.Context, id string) (*IntegrityReport, error) {
	check, err := svc.backend.VerifyContent(ctx, id)
	if err != nil {
		return nil, wrapAPIOperation("verify integrity", err)
	}
	return judgeContentCheck(id, check), nil
}

// judgeContentCheck turns what was read into the answer.
func judgeContentCheck(id string, check *sqlite.ContentCheck) *IntegrityReport {
	report := &IntegrityReport{
		ID:          id,
		TotalNodes:  check.TotalNodes,
		Mismatches:  append([]string{}, check.Mismatches...),
		NoHash:      append([]string{}, check.NoHash...),
		UIDUniqueOK: check.UIDReport == "" && check.Unfinished == "",
		UIDReport:   check.UIDReport,
		Unfinished:  check.Unfinished,
	}
	if id == "" || check.Integrity != "" {
		sound := check.Integrity == VerifyStatusOK
		report.IntegrityOK = &sound
	}
	if id != "" && check.Unfinished == "" {
		report.ContentHash = &check.StoredHash
	}
	report.Status = report.verdict(check.Integrity)
	report.Verified = report.Status == VerifyStatusOK
	return report
}
