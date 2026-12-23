// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/hyper-swe/mtix/internal/model"
)

// decisionBackgroundChars is the length under which a raise for a person
// reports little background. It counts characters, not quality (MTIX-219.71).
const decisionBackgroundChars = 400

// DecisionBackgroundGap reports that a raised decision for a person has little
// background. The decision is raised all the same.
type DecisionBackgroundGap struct {
	Characters int
	// Keyed: the request has a decision key, so a raise with the same key
	// replaces the card. Without one the asker withdraws it.
	Keyed bool
}

// decisionBackgroundGap measures the full background, or the whole context if
// there is no more than the short text. An agent's decision has no gap.
func decisionBackgroundGap(req *model.DecisionRequest) *DecisionBackgroundGap {
	if req.AnswerableBy == "any" {
		return nil
	}
	short, full := model.SplitDecisionContext(req.Context)
	if full == "" {
		full = short
	}
	n := utf8.RuneCountInString(strings.Trim(full, " \t\n"))
	if n >= decisionBackgroundChars {
		return nil
	}
	return &DecisionBackgroundGap{Characters: n, Keyed: req.Key != ""}
}

// Notice says what is missing. The caller adds how to replace the card in the
// words of its own interface.
func (g DecisionBackgroundGap) Notice(id string) string {
	return fmt.Sprintf("%s has little background (%d characters). The person deciding may not know enough. "+
		"Write: the situation, what was tried, cost and risk of each option, what happens without an answer, where the evidence is.",
		DecisionShortID(id), g.Characters)
}

// ToolWarning is the whole warning for callers of MCP and REST. Raising comes
// before withdrawing, so the person has a card also if the raise is refused.
func (g DecisionBackgroundGap) ToolWarning(id string) string {
	if g.Keyed {
		return g.Notice(id) + " To replace it: raise again with the same key, a new request_key and the full context."
	}
	return g.Notice(id) + " To replace it: raise again with a new request_key and the full context. When that has worked, withdraw " +
		DecisionShortID(id) + " with reason_code replaced (first look whether it was answered meanwhile)."
}

// ToolWarnings lists the warnings of a result for MCP and REST; nil when there
// are none.
func (r DecisionResult) ToolWarnings() []string {
	if r.Background == nil {
		return nil
	}
	return []string{r.Background.ToolWarning(r.DecisionID)}
}
