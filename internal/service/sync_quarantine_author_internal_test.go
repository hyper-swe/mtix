// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// TestRelayQuarantinedEvent_Author: a record relay ingest skipped shows the
// author its payload names, escaped, or unknown when the payload is no event
// (MTIX-112.17.16.55).
func TestRelayQuarantinedEvent_Author(t *testing.T) {
	for payload, want := range map[string]string{
		`{"author_id":"peer\u001b"}`: `peer\x1b`,
		"\xff not json":              "unknown",
		"":                           "unknown",
	} {
		var r sqlite.RelayQuarantineRow
		r.Payload = []byte(payload)

		require.Equal(t, want, relayQuarantinedEvent(r, "handle", "key").Author)
	}
}
