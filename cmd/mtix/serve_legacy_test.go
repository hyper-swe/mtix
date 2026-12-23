// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestServeLegacyAndPlainReply(t *testing.T) {
	for _, show := range []string{"true", "false"} {
		t.Run(show, func(t *testing.T) {
			initTestApp(t)
			_, err := app.configSvc.Set("decisions.show_legacy", show)
			require.NoError(t, err)
			ticket := newURLTestNode(t)
			id := newDecisionFixture(t).raise(t, ticket, "gate")
			addLegacyComment(t, "ask", ticket, "writer", "reader", "DECISION NEEDED: ship?", time.Now().UTC().Add(-time.Hour))
			addLegacyComment(t, "reply", ticket, testFounder, "agent-a", "yes", time.Now().UTC().Add(time.Minute))
			url := startServeCommand(t) + "/api/v1/decisions"
			res := callServe(t, "GET", url+"?to=reader", "", nil)
			require.Equal(t, 200, res.status)
			if show == "true" {
				require.Len(t, res.body["legacy"], 1)
			} else {
				require.Empty(t, res.body["legacy"])
			}
			require.Empty(t, callServe(t, "GET", url+"?to=other", "", nil).body["legacy"])
			card := callServe(t, "GET", url+"/"+id, "", nil)
			require.NotEmpty(t, card.body["possible_plain_reply_at"])
			require.Equal(t, "open", card.body["state"])
		})
	}
}
