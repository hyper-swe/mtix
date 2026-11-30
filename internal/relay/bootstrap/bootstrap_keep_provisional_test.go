// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package bootstrap_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/relay/bootstrap"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// optionsRecorder is an Importer that records the options it is given.
type optionsRecorder struct{ got sqlite.ImportReconcileOptions }

func (r *optionsRecorder) ImportReconcile(_ context.Context, _ *sqlite.ExportData,
	opts sqlite.ImportReconcileOptions) (*sqlite.ImportReconcileReport, *sqlite.ImportResult, error) {
	r.got = opts
	return &sqlite.ImportReconcileReport{}, &sqlite.ImportResult{}, nil
}

// A relay snapshot carries relay-minted provisional ids, which a joiner never
// renumbers (ADR-003 Addendum C): ImportSnapshot sets KeepProvisional whatever
// the caller passed, and leaves the caller's other options alone.
func TestImportSnapshot_AnyCallerOptions_KeepsProvisionalIDs(t *testing.T) {
	relayDir := t.TempDir()
	res, err := bootstrap.ExportSnapshot(context.Background(), exportReq(relayDir, newStore(t)))
	require.NoError(t, err)
	rec := &optionsRecorder{}
	_, err = bootstrap.ImportSnapshot(context.Background(), bootstrap.ImportRequest{
		Store: rec, Path: res.Path,
		Options: sqlite.ImportReconcileOptions{Mode: sqlite.ImportModeMerge, KeepProvisional: false, Force: true},
	})
	require.NoError(t, err)
	require.True(t, rec.got.KeepProvisional, "a snapshot import never renumbers a relay-carried task")
	require.Equal(t, sqlite.ImportModeMerge, rec.got.Mode)
	require.True(t, rec.got.Force, "the caller's other options pass through")
}
