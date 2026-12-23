// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// decisionActorJSON is {id, kind, model} (decision-wire-v1 Actor plus the id).
type decisionActorJSON struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Model string `json:"model,omitempty"`
}

type decisionAnswerJSON struct {
	ID         string            `json:"id"`
	Option     *string           `json:"option"`
	AnswerForm string            `json:"answer_form,omitempty"`
	InputValue *string           `json:"input_value"`
	Note       string            `json:"note"`
	Decider    decisionActorJSON `json:"decider"`
	Channel    string            `json:"channel"`
	At         string            `json:"at,omitempty"`
	Status     string            `json:"status,omitempty"`
}

type decisionTimelineJSON struct {
	EventID string `json:"event_id"`
	Kind    string `json:"kind"`
	Author  string `json:"author"`
	At      string `json:"at,omitempty"`
}

// decisionResource is the mtix.decision/1 card (ADR-008 section 9.2 and the
// additive answers[] of section 14.1). Now is empty while the ETag is
// computed, which removes it from the hashed bytes (section 9.2).
type decisionResource struct {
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
	AnswerableBy         string                        `json:"answerable_by,omitempty"`
	Question             string                        `json:"question,omitempty"`
	Context              string                        `json:"context"`
	Options              []model.DecisionOption        `json:"options"`
	Recommend            *model.DecisionRecommendation `json:"recommend"`
	Links                []model.DecisionLink          `json:"links"`
	MissingRequiredLinks []string                      `json:"missing_required_links"`
	Deadline             *string                       `json:"deadline,omitempty"`
	Key                  *string                       `json:"key,omitempty"`
	Category             *string                       `json:"category,omitempty"`
	Source               map[string]string             `json:"source"`
	RequiresOutcome      *bool                         `json:"requires_outcome,omitempty"`
	RaisedAt             *string                       `json:"raised_at"`
	EffectiveAnswer      *decisionAnswerJSON           `json:"effective_answer"`
	AgreeingAnswers      []string                      `json:"agreeing_answers"`
	ConflictingAnswers   []string                      `json:"conflicting_answers"`
	RefusedAnswers       []string                      `json:"refused_answers"`
	Answers              []decisionAnswerJSON          `json:"answers"`
	Outcome              *model.DecisionOutcome        `json:"outcome"`
	Withdrawn            *model.DecisionWithdraw       `json:"withdrawn"`
	SupersededBy         []string                      `json:"superseded_by"`
	InvalidReason        *string                       `json:"invalid_reason"`
	ClosedBy             *service.DecisionClosedBy     `json:"closed_by"`
	Now                  string                        `json:"now,omitempty"`
	Timeline             []decisionTimelineJSON        `json:"timeline"`
	ClosedAt             json.RawMessage               `json:"closed_at,omitempty"` // history list only; null = unknown
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func emptyToNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func rfc3339(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// viewFlagNames lists the presentation flags that are set, in ADR-008 order.
func viewFlagNames(f *service.DecisionFlags) []string {
	names := []string{}
	if f == nil {
		return names
	}
	for _, p := range []struct {
		on   bool
		name string
	}{
		{f.ClosedWithoutYourAnswer, "closed_without_your_answer"}, {f.AnsweredAsYouElsewhere, "answered_as_you_elsewhere"},
		{f.AnswerAfterWithdraw, "answer_after_withdraw"}, {f.NeedsUser, "needs_user"},
		{f.NeedsAttention, "needs_attention"}, {f.SetAside, "set_aside"},
		{f.AwaitingOutcomeStale, "awaiting_outcome_stale"}, {f.TicketMissing, "ticket_missing"},
		{f.Rebuilding, "rebuilding"},
	} {
		if p.on {
			names = append(names, p.name)
		}
	}
	return names
}

// foldFlagNames lists the fold flags of the card (ADR-008 section 3.4).
func foldFlagNames(c service.DecisionFoldCard) []string {
	names := []string{}
	for _, p := range []struct {
		on   bool
		name string
	}{
		{c.OutcomeConflict, "outcome_conflict"}, {c.DuplicateKeyConflict, "duplicate_key_conflict"},
		{c.KeyConflict, "key_conflict"}, {c.ReopenedAfterRefusal, "reopened_after_refusal"},
		{c.TicketDeleted, "ticket_deleted"}, {c.TicketMatchedByPath, "ticket_matched_by_path"},
		{c.Redacted, "redacted"}, {c.UnsupportedEvents, "unsupported_events"},
	} {
		if p.on {
			names = append(names, p.name)
		}
	}
	return names
}

// uuidV7Time returns the millisecond a UUIDv7 event id encodes; event ids are
// client-chosen, so it is display data only (ADR-008 raised_at note).
func uuidV7Time(id string) (time.Time, bool) {
	hex := strings.ReplaceAll(id, "-", "")
	if len(hex) != 32 || hex[12] != '7' {
		return time.Time{}, false
	}
	ms, err := strconv.ParseInt(hex[:12], 16, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.UnixMilli(ms).UTC(), true
}

func atOf(id string) string {
	if t, ok := uuidV7Time(id); ok {
		return rfc3339(t)
	}
	return ""
}

func answerJSON(a service.DecisionAnswerView) decisionAnswerJSON {
	out := decisionAnswerJSON{ID: a.ID, Option: emptyToNil(a.Option), AnswerForm: a.Form, InputValue: emptyToNil(a.InputValue), Note: a.Note,
		Decider: decisionActorJSON{ID: a.Author, Kind: a.Decider.Kind, Model: a.Decider.Model}, Channel: a.Channel, Status: a.Status}
	if a.At != nil {
		out.At = rfc3339(*a.At)
	}
	return out
}

// buildDecisionResource maps one service view to the card resource. Now is
// left empty; the caller sets it after hashing.
func (s *Server) buildDecisionResource(v service.DecisionView) decisionResource {
	r := decisionResource{PossiblePlainReplyAt: v.PossiblePlainReplyAt, Schema: "mtix.decision/1", ID: v.ID, ShortID: v.ShortID, State: string(v.Card.State),
		NodeID: v.NodeID, Flags: foldFlagNames(v.Card), ViewFlags: viewFlagNames(v.Flags), ViewFlagLabels: service.ViewFlagLabels(v.Flags), To: v.To,
		Asker: decisionActorJSON{ID: v.Asker}, Answerers: []string{}, Options: []model.DecisionOption{},
		Links: []model.DecisionLink{}, MissingRequiredLinks: []string{}, Source: map[string]string{},
		AgreeingAnswers: nonNilStrings(v.Card.AgreeingAnswers), ConflictingAnswers: nonNilStrings(v.Card.ConflictingAnswers),
		RefusedAnswers: nonNilStrings(v.Card.RefusedAnswers), SupersededBy: []string{}, Answers: []decisionAnswerJSON{},
		Timeline: []decisionTimelineJSON{}, InvalidReason: emptyToNil(v.Card.InvalidReason), ClosedBy: v.ClosedBy}
	if v.RaisedAt != nil {
		t := rfc3339(*v.RaisedAt)
		r.RaisedAt = &t
	}
	if req := v.Request; req != nil {
		r.fillRequest(req, s.decisionCfg)
	}
	for _, a := range v.Answers {
		aj := answerJSON(a)
		r.Answers = append(r.Answers, aj)
		if a.ID == v.Card.EffectiveAnswer {
			eff := aj
			eff.Status = ""
			r.EffectiveAnswer = &eff
		}
	}
	r.fillEvents(v)
	return r
}

func (r *decisionResource) fillRequest(req *model.DecisionRequest, cfg DecisionRESTConfig) {
	r.Asker.Kind, r.Asker.Model = req.Asker.Kind, req.Asker.Model
	r.AnswerableBy = req.AnswerableBy
	if r.AnswerableBy == "" {
		r.AnswerableBy = "user"
	}
	r.Question, r.Context = req.Question, req.Context
	if req.Answerers != nil {
		r.Answerers = req.Answerers
	}
	if req.Options != nil {
		r.Options = req.Options
	}
	if req.Links != nil {
		r.Links = req.Links
	}
	if req.Source != nil {
		r.Source = req.Source
	}
	r.Recommend = req.Recommend
	r.Deadline, r.Key, r.Category = emptyToNil(req.Deadline), emptyToNil(req.Key), emptyToNil(req.Category)
	ro := req.RequiresOutcome
	r.RequiresOutcome = &ro
	r.MissingRequiredLinks = []string{}
	if missing := service.MissingDecisionLink(req, cfg.RequiredLinkKind, cfg.RequireLink); missing != "" {
		r.MissingRequiredLinks = []string{missing}
	}
}

// fillEvents builds the timeline from every journal event of the card, in event
// order, and takes the outcome, the withdrawal and superseded_by from the
// service, which counts only the events that the fold counts.
func (r *decisionResource) fillEvents(v service.DecisionView) {
	c := v.Closing()
	r.Outcome, r.Withdrawn, r.SupersededBy = c.Outcome, c.Withdrawn, nonNilStrings(c.SupersededBy)
	for _, e := range v.Events {
		r.Timeline = append(r.Timeline, decisionTimelineJSON{EventID: e.ID, Kind: e.Payload.Kind, Author: e.Author, At: atOf(e.ID)})
	}
}
