// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"github.com/stretchr/testify/require"
	"path/filepath"
	"testing"
	"time"
)

func TestDecisionBoardPolicyRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg, err := NewConfigService(path)
	require.NoError(t, err)
	for _, pair := range [][2]string{{"decisions.require_link.gate-2", "review"}, {"decisions.max_refusals", "2"}, {"decisions.show_legacy", "false"}, {"decisions.legacy_window", "3d"}} {
		_, err = cfg.Set(pair[0], pair[1])
		require.NoError(t, err)
	}
	_, err = cfg.Set("decisions.require_link.bad\nname", "review")
	require.Error(t, err)
	cfg, err = NewConfigService(path)
	require.NoError(t, err)
	require.False(t, cfg.DecisionsShowLegacy())
	require.Equal(t, 72*time.Hour, cfg.DecisionsLegacyWindow())
	require.Equal(t, 2, cfg.DecisionMaxRefusals())
	require.Equal(t, "review", cfg.DecisionLinkKind("gate-2"))
	s, _ := realDecisionService(t, DecisionConfig{RequiredLinkKind: cfg.DecisionLinkKind})
	q := RaiseRequest{Author: "agent-a", TicketID: "MTIX-1", To: "reader", RequestKey: "raise1", Request: baseRequest()}
	q.Request.Category = "gate-2"
	q.Request.Links[0].Kind = "guide"
	_, err = s.Raise(t.Context(), q)
	wantCode(t, err, DecisionLinkRequired)
	q.Request.Links[0].Kind = "review"
	_, err = s.Raise(t.Context(), q)
	require.NoError(t, err)
}
