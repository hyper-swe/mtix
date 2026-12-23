// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The link-policy row passes when the category requirements were evaluated and
// is information when they are not available.
func TestDecisionHealth_LinkPolicy_PassWhenEvaluatedInfoWhenNot(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cfg    DecisionConfig
		status DoctorStatus
		detail string
	}{
		{"not evaluated", DecisionConfig{}, DoctorInfo, "not evaluated"},
		{"evaluated", DecisionConfig{RequiredLinkKind: func(string) string { return "" }}, DoctorPass, "has the links"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, _ := twoProcessBoard(t, tc.cfg)
			_, err := raiseAs(svc, "k1", "gate", "Start?")
			require.NoError(t, err)
			rows, err := svc.DecisionHealth(t.Context(), "founder", false, false)
			require.NoError(t, err)
			found := false
			for _, row := range rows {
				if row.ID == "decisions.link-policy" {
					found = true
					require.Equal(t, tc.status, row.Status)
					require.Contains(t, row.Detail, tc.detail)
				}
			}
			require.True(t, found, "the row is reported")
		})
	}
}
