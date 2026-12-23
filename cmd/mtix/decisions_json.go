// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// The --json card is the mtix.decision/1 resource of ADR-008 section 9.2.
// Stored text is printed exactly: JSON escaping, never terminal stripping.

type decisionActorJSON struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Model string `json:"model"`
}

type decisionAnswerJSON struct {
	ID         string            `json:"id"`
	Option     string            `json:"option"`
	AnswerForm string            `json:"answer_form,omitempty"`
	InputValue *string           `json:"input_value"`
	Note       string            `json:"note"`
	Decider    decisionActorJSON `json:"decider"`
	Channel    string            `json:"channel"`
	At         *time.Time        `json:"at"`
	Status     string            `json:"status,omitempty"`
}

type decisionOutcomeJSON struct {
	EventID     string                 `json:"event_id"`
	Author      string                 `json:"author"`
	Answer      string                 `json:"answer"`
	Result      string                 `json:"result"`
	SeenAnswers []string               `json:"seen_answers"`
	Receipt     *model.DecisionReceipt `json:"receipt"`
	Refusal     *model.DecisionRefusal `json:"refusal"`
}

type decisionWithdrawJSON struct {
	EventID    string                   `json:"event_id"`
	Author     string                   `json:"author"`
	ReasonCode string                   `json:"reason_code"`
	Reason     string                   `json:"reason"`
	Elsewhere  *model.DecisionElsewhere `json:"elsewhere"`
}

type decisionTimelineJSON struct {
	EventID string     `json:"event_id"`
	Kind    string     `json:"kind"`
	Author  string     `json:"author"`
	At      *time.Time `json:"at"`
}

type decisionCardJSON struct {
	PossiblePlainReplyAt *time.Time                    `json:"possible_plain_reply_at,omitempty"`
	Schema               string                        `json:"schema"`
	ID                   string                        `json:"id"`
	ShortID              string                        `json:"short_id"`
	State                string                        `json:"state"`
	Flags                []string                      `json:"flags"`
	ViewFlags            []string                      `json:"view_flags"`
	ViewFlagLabels       map[string]string             `json:"view_flag_labels,omitempty"`
	NodeID               string                        `json:"node_id"`
	Asker                decisionActorJSON             `json:"asker"`
	To                   string                        `json:"to"`
	Answerers            []string                      `json:"answerers"`
	AnswerableBy         string                        `json:"answerable_by"`
	Question             string                        `json:"question"`
	Context              string                        `json:"context"`
	Options              []model.DecisionOption        `json:"options"`
	Recommend            *model.DecisionRecommendation `json:"recommend"`
	Links                []model.DecisionLink          `json:"links"`
	Deadline             string                        `json:"deadline"`
	Key                  string                        `json:"key"`
	Category             string                        `json:"category"`
	Source               map[string]string             `json:"source"`
	RequiresOutcome      bool                          `json:"requires_outcome"`
	RaisedAt             *time.Time                    `json:"raised_at"`
	EffectiveAnswer      *decisionAnswerJSON           `json:"effective_answer"`
	AgreeingAnswers      []string                      `json:"agreeing_answers"`
	ConflictingAnswers   []string                      `json:"conflicting_answers"`
	RefusedAnswers       []string                      `json:"refused_answers"`
	Answers              []decisionAnswerJSON          `json:"answers"`
	Outcome              *decisionOutcomeJSON          `json:"outcome"`
	Withdrawn            *decisionWithdrawJSON         `json:"withdrawn"`
	SupersededBy         []string                      `json:"superseded_by"`
	InvalidReason        *string                       `json:"invalid_reason"`
	ClosedBy             *service.DecisionClosedBy     `json:"closed_by"`
	Timeline             []decisionTimelineJSON        `json:"timeline"`
}

// cardJSON maps one view onto the wire resource.
func cardJSON(v service.DecisionView) decisionCardJSON {
	req := v.Request
	if req == nil {
		req = &model.DecisionRequest{}
	}
	c := decisionCardJSON{PossiblePlainReplyAt: v.PossiblePlainReplyAt,
		Schema: "mtix.decision/1", ID: v.ID, ShortID: v.ShortID, State: string(v.Card.State),
		Flags: foldFlagNames(v.Card), ViewFlags: viewFlagNames(v.Flags), ViewFlagLabels: service.ViewFlagLabels(v.Flags), NodeID: v.NodeID,
		Asker: decisionActorJSON{ID: v.Asker, Kind: req.Asker.Kind, Model: req.Asker.Model}, To: v.To,
		Answerers: nonNil(req.Answerers), AnswerableBy: answerableBy(req), Question: req.Question, Context: req.Context,
		Options: nonNil(req.Options), Recommend: req.Recommend, Links: nonNil(req.Links), Deadline: req.Deadline,
		Key: req.Key, Category: req.Category, Source: req.Source, RequiresOutcome: req.RequiresOutcome, RaisedAt: v.RaisedAt,
		AgreeingAnswers: nonNil(v.Card.AgreeingAnswers), ConflictingAnswers: nonNil(v.Card.ConflictingAnswers),
		RefusedAnswers: nonNil(v.Card.RefusedAnswers), SupersededBy: nonNil(v.Card.SupersededBy),
		Outcome: outcomeOf(v), Withdrawn: withdrawOf(v), ClosedBy: v.ClosedBy, Timeline: timelineOf(v),
	}
	c.Answers = make([]decisionAnswerJSON, 0, len(v.Answers))
	for _, a := range v.Answers {
		j := answerOf(a)
		c.Answers = append(c.Answers, j)
		if a.ID == v.Card.EffectiveAnswer && a.ID != "" {
			eff := j
			c.EffectiveAnswer = &eff
		}
	}
	if v.Card.InvalidReason != "" {
		r := v.Card.InvalidReason
		c.InvalidReason = &r
	}
	return c
}

// answerableBy applies the wire default: an absent value means user.
func answerableBy(r *model.DecisionRequest) string {
	if r.AnswerableBy == "" {
		return "user"
	}
	return r.AnswerableBy
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func answerOf(a service.DecisionAnswerView) decisionAnswerJSON {
	j := decisionAnswerJSON{ID: a.ID, Option: a.Option, AnswerForm: a.Form, Note: a.Note, Channel: a.Channel, At: a.At, Status: a.Status,
		Decider: decisionActorJSON{ID: a.Author, Kind: a.Decider.Kind, Model: a.Decider.Model}}
	if a.InputValue != "" {
		in := a.InputValue
		j.InputValue = &in
	}
	return j
}

func foldFlagNames(c service.DecisionFoldCard) []string {
	out := []string{}
	for _, f := range []struct {
		on   bool
		name string
	}{
		{c.ReopenedAfterRefusal, "reopened_after_refusal"}, {c.KeyConflict, "key_conflict"},
		{c.DuplicateKeyConflict, "duplicate_key_conflict"}, {c.OutcomeConflict, "outcome_conflict"},
		{c.TicketDeleted, "ticket_deleted"}, {c.TicketMatchedByPath, "ticket_matched_by_path"},
		{c.Redacted, "redacted"}, {c.UnsupportedEvents, "unsupported_events"},
	} {
		if f.on {
			out = append(out, f.name)
		}
	}
	return out
}

// flagNeedsUser names the refusal-limit flag in both CLI and REST JSON.
const flagNeedsUser = "needs_user"

// viewFlagNames lists the presentation flags that are set; nil flags (no
// viewer) give an empty list.
func viewFlagNames(f *service.DecisionFlags) []string {
	out := []string{}
	if f == nil {
		return out
	}
	for _, p := range []struct {
		on   bool
		name string
	}{
		{f.ClosedWithoutYourAnswer, "closed_without_your_answer"}, {f.AnsweredAsYouElsewhere, "answered_as_you_elsewhere"},
		{f.AnswerAfterWithdraw, "answer_after_withdraw"}, {f.NeedsUser, flagNeedsUser}, {f.SetAside, "set_aside"},
		{f.NeedsAttention, "needs_attention"}, {f.AwaitingOutcomeStale, "awaiting_outcome_stale"},
		{f.TicketMissing, "ticket_missing"}, {f.Rebuilding, "rebuilding"},
	} {
		if p.on {
			out = append(out, p.name)
		}
	}
	return out
}

func outcomeOf(v service.DecisionView) *decisionOutcomeJSON {
	c := v.Closing()
	e, o := c.OutcomeEvent, c.Outcome
	if e == nil {
		return nil
	}
	return &decisionOutcomeJSON{EventID: e.ID, Author: e.Author, Answer: o.Answer, Result: o.Result,
		SeenAnswers: nonNil(o.SeenAnswers), Receipt: o.Receipt, Refusal: o.Refusal}
}

func withdrawOf(v service.DecisionView) *decisionWithdrawJSON {
	for i := range v.Events {
		e := &v.Events[i]
		if e.DecodeErr != nil || e.Author != v.Asker || e.Payload.DecisionWithdraw == nil {
			continue
		}
		w := e.Payload.DecisionWithdraw
		return &decisionWithdrawJSON{EventID: e.ID, Author: e.Author, ReasonCode: w.ReasonCode, Reason: w.Reason, Elsewhere: w.Elsewhere}
	}
	return nil
}

func timelineOf(v service.DecisionView) []decisionTimelineJSON {
	out := make([]decisionTimelineJSON, 0, len(v.Events))
	for i := range v.Events {
		e := &v.Events[i]
		kind := e.Payload.Kind
		if e.DecodeErr != nil {
			kind = "invalid"
		}
		out = append(out, decisionTimelineJSON{EventID: e.ID, Kind: kind, Author: e.Author, At: service.DecisionEventTime(e.ID)})
	}
	return out
}

// flagWords turns snake_case flag names into the words a person reads.
func flagWords(names []string) string {
	words := make([]string, 0, len(names))
	for _, n := range names {
		if n == service.UnconfirmedAnswerFlag {
			words = append(words, service.UnconfirmedAnswerLabel)
			continue
		}
		words = append(words, strings.ReplaceAll(n, "_", " "))
	}
	return strings.Join(words, ", ")
}
