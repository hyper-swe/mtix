// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/hyper-swe/mtix/internal/hooks"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// Both initial dispatch and lease recovery use the same ordered choices.
// One hook owns one claim per journal event, even if several names match.
func selectTriggers(h hooks.Hook, choices []hooks.Event) []hooks.Event {
	var matches []hooks.Event
	for _, e := range choices {
		if e.Name != "" && h.Matches(e) {
			matches = append(matches, e)
		}
	}
	return matches
}

func (d *HooksDispatcher) triggers(ctx context.Context, cfg hooks.Config, je sqlite.JournalEvent) ([]hooks.Event, error) {
	base := NormalizeEvent(je)
	ordinary := []hooks.Event{base}
	if base.Name != hooks.EventCommentAddressed || !needsDecisionTriggers(cfg) {
		return ordinary, nil
	}
	var p struct {
		Decision json.RawMessage `json:"decision"`
	}
	if json.Unmarshal(je.Payload, &p) != nil || len(p.Decision) == 0 {
		return ordinary, nil
	}
	j, err := d.store.DecisionHookPrefix(ctx, je)
	if err != nil {
		return nil, fmt.Errorf("decision hook prefix: %w", err)
	}
	if len(j.Scope) == 0 || j.Scope[len(j.Scope)-1].EventID != je.EventID {
		return ordinary, nil
	}
	events := make([]DecisionFoldEvent, 0, len(j.Scope))
	for _, row := range j.Scope {
		v, decodeErr := model.DecodeDecision(row.Decision, row.Author, false)
		events = append(events, NewDecisionFoldEvent(model.SyncEvent{EventID: row.EventID, AuthorID: row.Author}, row.To, v, decodeErr))
	}
	var deletes []DecisionDelete
	for _, del := range j.ScopeDeletes {
		deletes = append(deletes, DecisionDelete{UID: del.UID, NodeID: del.NodeID, Path: del.Path, Cascade: del.Cascade})
	}
	return append(ordinary, decisionChanges(base, events, deletes)...), nil
}

func needsDecisionTriggers(cfg hooks.Config) bool {
	names := hooks.DecisionEvents()
	for _, h := range cfg.Hooks {
		for _, name := range h.Match.Events {
			if slices.Contains(names, name) {
				return true
			}
		}
	}
	return false
}

func decisionChanges(base hooks.Event, events []DecisionFoldEvent, deletes []DecisionDelete) []hooks.Event {
	if len(events) == 0 {
		return nil
	}
	last := events[len(events)-1]
	prior := events[:len(events)-1]
	if last.invalidReason() != "" {
		return nil
	}
	priorSet, currentSet := canonicalDecisions(prior), canonicalDecisions(events)
	id := currentSet.resolve(last.Payload.Target)
	if last.Payload.Kind == "request" {
		id = currentSet.resolve(last.ID)
	}
	oldID := priorDecisionID(id, priorSet, currentSet)
	before, after := FoldDecisions(prior, deletes), FoldDecisions(events, deletes)
	old, cur := before[oldID], after[id]
	if cur.State == "" || cur.State == DecisionInvalid {
		return nil
	}
	base.DecisionIDs = []string{id}
	base.DecisionState = string(cur.State)
	var out []hooks.Event
	emit := func(name string, row *DecisionFoldEvent) {
		e := base
		e.Name = "decision." + name
		e.Author, e.ToAgent = row.Author, row.To
		out = append(out, e)
	}
	if old.State == "" {
		emit("raised", &last)
	}
	prev, now := effectiveFacts(oldID, priorSet), effectiveFacts(id, currentSet)
	prev.align(currentSet)
	if answer := freshAnswer(old, prev, now); answer != nil {
		emit("answered", answer)
	}
	if old.State != cur.State {
		emitDecisionTransition(events, cur, currentSet, id, now.author, emit)
	}
	if last.Payload.Kind == "request" {
		// An alias can resolve a pending supersedes edge. Only this
		// request can have changed its canonical ID in this step.
		if oldID != id {
			before[id] = old
		}
		out = appendSuperseded(out, base, events, before, after)
	}
	emitFreshOutcomes(events, prev, now, emit)
	return out
}

func priorDecisionID(id string, priorSet, currentSet decisionSet) string {
	// A smaller echo can change the representative without adding a fact.
	oldID := id
	for _, row := range priorSet.members {
		if currentSet.resolve(row.ID) == id {
			oldID = row.ID
			break
		}
	}
	return oldID
}

func emitDecisionTransition(events []DecisionFoldEvent, cur DecisionFoldCard, currentSet decisionSet, id, author string, emit func(string, *DecisionFoldEvent)) {
	switch cur.State {
	case DecisionConflicted:
		for i := len(events) - 1; i >= 0; i-- {
			if slices.Contains(cur.ConflictingAnswers, events[i].ID) {
				emit("conflicted", &events[i])
				return
			}
		}
	case DecisionWithdrawn:
		for i := range events {
			row := &events[i]
			if row.Payload.Kind == "withdraw" && currentSet.resolve(row.Payload.Target) == id && row.Author == author && row.invalidReason() == "" {
				emit("withdrawn", row)
				return
			}
		}
	}
}

func emitFreshOutcomes(events []DecisionFoldEvent, prev, now noticeFacts, emit func(string, *DecisionFoldEvent)) {
	// Iterate in journal order, not map order, including during claim recovery.
	for i := range events {
		row := &events[i]
		if now.outcomes[row.ID] && !prev.outcomes[row.ID] {
			emit("outcome", row)
		}
	}
}

func appendSuperseded(out []hooks.Event, base hooks.Event, events []DecisionFoldEvent, before, after map[string]DecisionFoldCard) []hooks.Event {
	for _, req := range events {
		if req.Payload.DecisionRequest == nil {
			continue
		}
		c := after[req.ID]
		if c.State != DecisionSuperseded || before[req.ID].State == DecisionSuperseded {
			continue
		}
		e := base
		e.Name, e.DecisionState, e.DecisionIDs = "decision.superseded", string(c.State), []string{req.ID}
		e.ToAgent = req.To
		if paths := req.Payload.Ticket.Paths; len(paths) > 0 {
			e.NodeID = paths[0]
		}
		out = append(out, e)
	}
	return out
}

type noticeFacts struct {
	author   string
	answers  map[string]*DecisionFoldEvent
	outcomes map[string]bool
}

// A prefix can gain a first valid answer even if its card never passes
// through "answered". After a refusal only a fresh answer counts again.
func freshAnswer(old DecisionFoldCard, prev, now noticeFacts) *DecisionFoldEvent {
	if len(prev.answers) > 0 && (old.State != DecisionOpen || !old.ReopenedAfterRefusal) {
		return nil
	}
	var first *DecisionFoldEvent
	for id, row := range now.answers {
		if prev.answers[id] != nil {
			continue
		}
		if first == nil || id < first.ID {
			first = row
		}
	}
	return first
}

// Compare the two prefixes under the same aliases. An echo can unlock
// a reference but does not create a new logical answer or outcome.
func (f *noticeFacts) align(set decisionSet) {
	for id, row := range f.answers {
		f.answers[set.resolve(id)] = row
	}
	for id := range f.outcomes {
		f.outcomes[set.resolve(id)] = true
	}
}

func effectiveFacts(id string, set decisionSet) noticeFacts {
	var req *DecisionFoldEvent
	for _, e := range set.members {
		if e.ID == id && e.Payload.DecisionRequest != nil {
			req = e
			break
		}
	}
	if req == nil {
		return noticeFacts{}
	}
	facts := collectNoticeAnswers(id, req, set)
	return noticeFactsForRequest(id, req, set, facts)
}

func collectNoticeAnswers(id string, req *DecisionFoldEvent, set decisionSet) decisionAnswers {
	facts := newDecisionAnswers()
	for _, e := range set.members {
		if e.invalidReason() == "" && set.resolve(e.Payload.Target) == id {
			facts.collect(req, e, set)
		}
	}
	return facts
}

func noticeFactsForRequest(id string, req *DecisionFoldEvent, set decisionSet, facts decisionAnswers) noticeFacts {
	out := noticeFacts{author: req.Author, answers: map[string]*DecisionFoldEvent{}, outcomes: map[string]bool{}}
	for _, e := range set.members {
		if _, ok := facts.valid[e.ID]; ok {
			out.answers[e.ID] = e
		}
		o := e.Payload.DecisionOutcome
		if o == nil || e.invalidReason() != "" || set.resolve(e.Payload.Target) != id || e.Author != req.Author {
			continue
		}
		valid := func(ref string) bool { _, ok := facts.valid[set.resolve(ref)]; return ok }
		if o.Result == "applied" && req.Payload.RequiresOutcome && valid(o.Answer) || o.Result == "refused" && slices.ContainsFunc(o.SeenAnswers, valid) {
			out.outcomes[e.ID] = true
		}
	}
	return out
}
