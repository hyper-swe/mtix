// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// MTIX-219.54 test 34: every surface takes the label from one place.
func TestViewFlagLabels_OnlyTheUnconfirmedAnswer(t *testing.T) {
	require.Nil(t, ViewFlagLabels(nil))
	require.Nil(t, ViewFlagLabels(&DecisionFlags{SetAside: true}))
	require.Equal(t, map[string]string{"answered_as_you_elsewhere": "answered under your id; local origin not confirmed"},
		ViewFlagLabels(&DecisionFlags{AnsweredAsYouElsewhere: true}))
}
