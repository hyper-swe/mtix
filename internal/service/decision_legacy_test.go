// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/service"
)

var legacyT0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func legacyAsk(id string, at time.Time, body string) service.LegacyComment {
	return service.LegacyComment{EventID: id, Ticket: "MTIX-7", Author: "writer-a", To: "owner", Body: body, At: at}
}

// TestIsLegacyDecision_Detection pins ADR-008 section 10 detection: an
// addressed comment, no decision object, trimmed body starting with the
// case-sensitive prefix.
func TestIsLegacyDecision_Detection(t *testing.T) {
	base := legacyAsk("e1", legacyT0, "DECISION NEEDED: ship it?")
	cases := map[string]struct {
		edit func(*service.LegacyComment)
		want bool
	}{
		"prefixed addressed comment":      {func(*service.LegacyComment) {}, true},
		"leading and trailing whitespace": {func(c *service.LegacyComment) { c.Body = " \n\t DECISION NEEDED: ship it? \n" }, true},
		"prefix alone":                    {func(c *service.LegacyComment) { c.Body = "DECISION NEEDED:" }, true},
		"lower case is not the prefix":    {func(c *service.LegacyComment) { c.Body = "decision needed: ship it?" }, false},
		"mixed case is not the prefix":    {func(c *service.LegacyComment) { c.Body = "Decision Needed: ship it?" }, false},
		"no colon":                        {func(c *service.LegacyComment) { c.Body = "DECISION NEEDED ship it?" }, false},
		"prefix not at the start":         {func(c *service.LegacyComment) { c.Body = "Note. DECISION NEEDED: ship it?" }, false},
		"structured fallback body":        {func(c *service.LegacyComment) { c.Body = "DECISION NEEDED (d-1a2b3c4d): ship it?" }, false},
		"not addressed":                   {func(c *service.LegacyComment) { c.To = "" }, false},
		"carries a decision object":       {func(c *service.LegacyComment) { c.HasDecision = true }, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := base
			tc.edit(&c)
			assert.Equal(t, tc.want, service.IsLegacyDecision(c))
		})
	}
}

// TestLegacyDecisions_WindowAndLeaveRules pins when an entry is listed: until
// a later reply from the addressee to the asker on the same ticket, and for
// decisions.legacy_window after it was written.
func TestLegacyDecisions_WindowAndLeaveRules(t *testing.T) {
	ask := legacyAsk("e1", legacyT0, "DECISION NEEDED: ship it?")
	window := 14 * 24 * time.Hour
	reply := func(id string, at time.Time) service.LegacyComment {
		return service.LegacyComment{EventID: id, Ticket: "MTIX-7", Author: "owner", To: "writer-a", Body: "yes", At: at}
	}
	cases := map[string]struct {
		comments []service.LegacyComment
		now      time.Time
		open     bool
	}{
		"open inside the window":                     {[]service.LegacyComment{ask}, legacyT0.Add(window - time.Millisecond), true},
		"leaves exactly at the window":               {[]service.LegacyComment{ask}, legacyT0.Add(window), false},
		"leaves after the window":                    {[]service.LegacyComment{ask}, legacyT0.Add(window + time.Hour), false},
		"later reply closes it":                      {[]service.LegacyComment{ask, reply("e2", legacyT0.Add(time.Minute))}, legacyT0.Add(time.Hour), false},
		"reply listed first still closes it":         {[]service.LegacyComment{reply("e2", legacyT0.Add(time.Minute)), ask}, legacyT0.Add(time.Hour), false},
		"same-time reply with later id closes":       {[]service.LegacyComment{ask, reply("e2", legacyT0)}, legacyT0.Add(time.Hour), false},
		"same-time reply with earlier id is earlier": {[]service.LegacyComment{ask, reply("e0", legacyT0)}, legacyT0.Add(time.Hour), true},
		"earlier reply does not close it":            {[]service.LegacyComment{reply("e0", legacyT0.Add(-time.Minute)), ask}, legacyT0.Add(time.Hour), true},
		"reply on another ticket does not close it": {[]service.LegacyComment{ask, func() service.LegacyComment {
			r := reply("e2", legacyT0.Add(time.Minute))
			r.Ticket = "MTIX-8"
			return r
		}()}, legacyT0.Add(time.Hour), true},
		"reply from someone else does not close it": {[]service.LegacyComment{ask, func() service.LegacyComment {
			r := reply("e2", legacyT0.Add(time.Minute))
			r.Author = "writer-b"
			return r
		}()}, legacyT0.Add(time.Hour), true},
		"reply addressed to someone else does not close it": {[]service.LegacyComment{ask, func() service.LegacyComment {
			r := reply("e2", legacyT0.Add(time.Minute))
			r.To = "writer-b"
			return r
		}()}, legacyT0.Add(time.Hour), true},
		"structured reply closes it too": {[]service.LegacyComment{ask, func() service.LegacyComment {
			r := reply("e2", legacyT0.Add(time.Minute))
			r.HasDecision = true
			return r
		}()}, legacyT0.Add(time.Hour), false},
		"asker following up does not close it": {[]service.LegacyComment{ask, legacyAsk("e2", legacyT0.Add(time.Minute), "ping")}, legacyT0.Add(time.Hour), true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := service.LegacyDecisions(tc.comments, tc.now, window)
			if !tc.open {
				assert.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			assert.Equal(t, service.LegacyDecision{EventID: "e1", Ticket: "MTIX-7", Asker: "writer-a", To: "owner",
				Body: "DECISION NEEDED: ship it?", At: legacyT0, Reply: `mtix comment MTIX-7 --to writer-a "…"`}, got[0])
		})
	}
}

// TestLegacyDecisions_DefaultWindowAndOrder pins the 14 day default for a
// zero window, oldest-first order, and that non-legacy comments are skipped.
func TestLegacyDecisions_DefaultWindowAndOrder(t *testing.T) {
	assert.Equal(t, 14*24*time.Hour, service.DefaultLegacyWindow)
	old := legacyAsk("e1", legacyT0, "DECISION NEEDED: one")
	newer := legacyAsk("e3", legacyT0.Add(time.Hour), "DECISION NEEDED: two")
	plain := legacyAsk("e2", legacyT0.Add(time.Minute), "just a note")
	now := legacyT0.Add(14*24*time.Hour - time.Millisecond)

	for _, w := range []time.Duration{0, -time.Hour} {
		got := service.LegacyDecisions([]service.LegacyComment{newer, plain, old}, now, w)
		require.Len(t, got, 2, "window %v", w)
		assert.Equal(t, []string{"e1", "e3"}, []string{got[0].EventID, got[1].EventID})
	}
	assert.Len(t, service.LegacyDecisions([]service.LegacyComment{old, newer}, legacyT0.Add(14*24*time.Hour+30*time.Minute), 0), 1,
		"the older entry has left under the default window, the newer has not")
	assert.Empty(t, service.LegacyDecisions(nil, now, 0))
}

// TestLegacyReplyLine_QuotesWhatAShellWouldRead pins the copyable reply line.
func TestLegacyReplyLine_QuotesWhatAShellWouldRead(t *testing.T) {
	cases := map[string][2]string{
		`mtix comment MTIX-7 --to writer-a "…"`:          {"MTIX-7", "writer-a"},
		`mtix comment MTIX-7.1 --to dev@example.com "…"`: {"MTIX-7.1", "dev@example.com"},
		`mtix comment MTIX-7 --to 'Ann Lee' "…"`:         {"MTIX-7", "Ann Lee"},
		`mtix comment MTIX-7 --to 'o'\''brien' "…"`:      {"MTIX-7", "o'brien"},
		`mtix comment MTIX-7 --to '$(rm -rf x)' "…"`:     {"MTIX-7", "$(rm -rf x)"},
		`mtix comment MTIX-7 --to '' "…"`:                {"MTIX-7", ""},
		`mtix comment 'MTIX 7;x' --to writer-a "…"`:      {"MTIX 7;x", "writer-a"},
	}
	for want, in := range cases {
		assert.Equal(t, want, service.LegacyReplyLine(in[0], in[1]))
	}
}
