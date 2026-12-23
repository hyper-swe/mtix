// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/hyper-swe/mtix/internal/service"
)

const (
	decisionViewHistory   = "history"
	maxDecisionQueryRunes = 200
)

// historyParams are the list parameters of MTIX-219.68. Presence counts, not
// the value: an empty one is a mistake and never an unfiltered list.
var historyParams = []string{"view", "q", "until", "project"}

// refuseFrontendHistory keeps the search over the whole board away from a
// front-end token, which stands for one person.
func refuseFrontendHistory(c *gin.Context, p *DecisionPrincipal) error {
	if p == nil || p.Route != DecisionRouteFrontend {
		return nil
	}
	for _, name := range historyParams {
		if _, ok := c.GetQuery(name); ok {
			return &DecisionAPIError{Status: http.StatusForbidden, Code: codeNotAllowedViaFront,
				Msg: name + " is not available through a front-end token",
				Fix: "list without " + strings.Join(historyParams, ", ")}
		}
	}
	return nil
}

// parseHistoryQuery reads the four history parameters into f.
func parseHistoryQuery(c *gin.Context, f *service.DecisionFilter) error {
	if view, ok := c.GetQuery("view"); ok && view != decisionViewHistory {
		return decisionBadBody("view must be " + decisionViewHistory)
	} else if !ok {
		for _, name := range historyParams[1:] {
			if _, given := c.GetQuery(name); given {
				return decisionBadBody(name + " needs view=" + decisionViewHistory)
			}
		}
		return nil
	}
	f.History = true
	if err := checkHistoryState(f.State); err != nil {
		return err
	}
	if raw, ok := c.GetQuery("q"); ok {
		f.Query = strings.TrimSpace(raw)
		if n := utf8.RuneCountInString(f.Query); n == 0 || n > maxDecisionQueryRunes || !utf8.ValidString(f.Query) {
			return decisionBadBody("q must be 1 to 200 characters of text")
		}
	}
	if raw, ok := c.GetQuery("project"); ok {
		if raw == "" {
			return decisionBadBody("project must be a ticket prefix, such as MTIX")
		}
		f.Project = raw
	}
	if raw, ok := c.GetQuery("until"); ok {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return decisionBadBody("until must be an RFC 3339 time")
		}
		f.Until = t
	}
	return nil
}

// checkHistoryState refuses a state that no closed decision has: the empty
// page it gives would read as "nothing was decided".
func checkHistoryState(state string) error {
	if state == "" {
		return nil
	}
	var known []string
	for _, s := range service.DecisionHistoryStates() {
		if state == string(s) {
			return nil
		}
		known = append(known, string(s))
	}
	return decisionBadBody("with view=" + decisionViewHistory + ", state must be one of " + strings.Join(known, ", "))
}

// fillHistory adds what only a history reply carries. Items are in page order.
func (env *decisionListJSON) fillHistory(page service.DecisionPage) {
	env.View = decisionViewHistory
	env.UnknownTimeLeftOut, env.AwaitingOutcome = &page.UnknownTimeLeftOut, &page.AwaitingOutcome
	for i, v := range page.Views {
		env.Items[i].ClosedAt = json.RawMessage("null")
		if v.ClosedAt != nil {
			env.Items[i].ClosedAt = json.RawMessage(`"` + rfc3339(*v.ClosedAt) + `"`)
		}
	}
}
