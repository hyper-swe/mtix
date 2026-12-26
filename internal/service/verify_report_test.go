// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// TestJudgeContentCheck_OrderOfFindings verifies which finding names the result
// when there is more than one, and that only a full check is proven (MTIX-368).
func TestJudgeContentCheck_OrderOfFindings(t *testing.T) {
	one, two := []string{"T-1"}, []string{"T-2"}
	for _, tc := range []struct {
		name    string
		id      string
		check   sqlite.ContentCheck
		status  string
		damaged bool
		uidOK   bool
	}{
		{"all good", "", sqlite.ContentCheck{Integrity: "ok"}, VerifyStatusOK, false, true},
		{"one node good", "T-1", sqlite.ContentCheck{TotalNodes: 1, StoredHash: "h"}, VerifyStatusOK, false, true},
		{"missing", "", sqlite.ContentCheck{Integrity: "ok", TotalNodes: 2, NoHash: one}, VerifyStatusNotChecked, false, true},
		{"mismatch over missing", "", sqlite.ContentCheck{Integrity: "ok", TotalNodes: 2, NoHash: one, Mismatches: two}, VerifyStatusMismatch, false, true},
		{"shared uid over missing", "", sqlite.ContentCheck{Integrity: "ok", TotalNodes: 2, NoHash: one, UIDReport: "shared"}, VerifyStatusMismatch, false, false},
		{"damage over everything", "", sqlite.ContentCheck{Integrity: "bad page", TotalNodes: 2, NoHash: one, Mismatches: two, UIDReport: "shared"}, "bad page", true, false},
		{"damage, a row read twice", "", sqlite.ContentCheck{Integrity: "bad page", TotalNodes: 2, NoHash: one, Mismatches: one}, "bad page", true, true},
		{"damage, not read to the end", "", sqlite.ContentCheck{Integrity: "bad page", Unfinished: "why"}, "bad page", true, false},
		{"one node missing", "T-1", sqlite.ContentCheck{TotalNodes: 1, NoHash: one}, VerifyStatusNotChecked, false, true},
		{"one node with unreadable labels and no hash", "T-1", sqlite.ContentCheck{TotalNodes: 1, Mismatches: one}, VerifyStatusMismatch, false, true},
		{"one node, damage ended the read", "T-1", sqlite.ContentCheck{Integrity: "malformed", Unfinished: "malformed"}, "malformed", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := judgeContentCheck(tc.id, &tc.check)
			assert.Equal(t, tc.status, report.Status)
			assert.Equal(t, tc.status == VerifyStatusOK, report.Verified)
			assert.True(t, report.Consistent(), "a reader must accept every report that verify gives")
			assert.Equal(t, tc.damaged, report.Damaged())
			assert.Equal(t, tc.uidOK, report.UIDUniqueOK)
			assert.Equal(t, tc.check.Unfinished, report.Unfinished)

			raw, err := json.Marshal(report)
			require.NoError(t, err)
			assert.NotContains(t, string(raw), "null", "the lists are never null")
			var fields map[string]any
			require.NoError(t, json.Unmarshal(raw, &fields))
			_, integrity := fields["integrity_check"]
			_, hash := fields["content_hash"]
			assert.Equal(t, tc.id == "" || tc.damaged, integrity)
			assert.Equal(t, tc.id != "" && !tc.damaged, hash)
		})
	}
}

// TestIntegrityReport_Consistent_RefusesWhatVerifyCannotGive verifies one
// contradiction for each rule; the routed command's tests have the full list.
func TestIntegrityReport_Consistent_RefusesWhatVerifyCannotGive(t *testing.T) {
	for name, change := range map[string]func(r *IntegrityReport){
		"status without its finding":   func(r *IntegrityReport) { r.Status, r.Verified = VerifyStatusMismatch, false },
		"verified without status ok":   func(r *IntegrityReport) { r.Verified = false },
		"shared uid without its text":  func(r *IntegrityReport) { r.Status, r.Verified, r.UIDUniqueOK = VerifyStatusMismatch, false, false },
		"not finished without damage":  func(r *IntegrityReport) { r.Unfinished = "why" },
		"damage without SQLite's text": func(r *IntegrityReport) { *r.IntegrityOK = false },
		"board without its check":      func(r *IntegrityReport) { r.IntegrityOK = nil },
		"one node without its hash":    func(r *IntegrityReport) { r.ID, r.IntegrityOK = "T-1", nil },
		"count below zero":             func(r *IntegrityReport) { r.TotalNodes = -1 },
		"sound board, one node twice": func(r *IntegrityReport) {
			r.Status, r.Verified, r.TotalNodes, r.Mismatches = VerifyStatusMismatch, false, 2, []string{"T-1", "T-1"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			report := judgeContentCheck("", &sqlite.ContentCheck{Integrity: "ok", TotalNodes: 1})
			require.True(t, report.Consistent())
			change(report)
			assert.False(t, report.Consistent())
		})
	}
}
