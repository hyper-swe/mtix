// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	mtixhttp "github.com/hyper-swe/mtix/internal/api/http"
	"github.com/stretchr/testify/require"
	"io"
	"testing"
)

func TestDecisionStopWarnings(t *testing.T) {
	pending := decisionStopWarning(errors.Join(mtixhttp.ErrDecisionCleanupPending, io.EOF))
	require.Contains(t, pending, "pending")
	require.Contains(t, pending, "restart")
	require.Equal(t, "could not remove the decision server registration", decisionStopWarning(io.EOF))
}
