// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// TestDoctor_DecisionsLegacy_ReadFailureWarns pins the row when the addressed
// comments cannot be read: a warn row naming the error, not a
// silently missing row.
func TestDoctor_DecisionsLegacy_ReadFailureWarns(t *testing.T) {
	initTestApp(t)
	prev := legacyCommentsSince
	legacyCommentsSince = func(context.Context, time.Time) ([]sqlite.AddressedComment, error) {
		return nil, errors.New("disk on fire")
	}
	t.Cleanup(func() { legacyCommentsSince = prev })

	row, out := legacyDoctorRows(t)
	require.NotNil(t, row, out)
	assert.Equal(t, "warn", row.Status)
	assert.Equal(t, "could not read addressed comments: disk on fire", row.Detail)
}
