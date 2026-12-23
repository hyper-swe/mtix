// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// mtix doctor and mtix sync doctor open without repairing; other commands repair.
func TestOnlyDiagnoses_DoctorCommandsOnly(t *testing.T) {
	require.True(t, onlyDiagnoses(newDoctorCmd()))
	require.True(t, onlyDiagnoses(newSyncDoctorCmd()))
	require.False(t, onlyDiagnoses(newDecisionsCmd()))
}
