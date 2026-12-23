// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// decisionChannel and decisionDeciderKind are what an MCP caller declares. A
// person answers only through a terminal, so the service
// refuses this channel on any decision that is not answerable_by "any".
const (
	decisionChannel     = "mcp"
	decisionDeciderKind = "agent"
)

// RegisterDecisionTools registers the mtix_decision_* tools (ADR-008 section
// 9.2). The acting identity is the server's configured author; with none the
// service refuses with IDENTITY_REQUIRED. The human-only operations (ack,
// set-aside, session) have no tool.
func RegisterDecisionTools(reg *ToolRegistry, svc *service.DecisionService, opts ...ToolOption) {
	author := applyToolOptions(opts).author
	registerDecisionList(reg, svc, author)
	registerDecisionShow(reg, svc, author)
	registerDecisionRaise(reg, svc, author)
	registerDecisionAnswer(reg, svc, author)
	registerDecisionOutcome(reg, svc, author)
	registerDecisionWithdraw(reg, svc, author)
}

// decisionFailure turns a service error into a tool error that leads with the
// stable code, so an agent can branch on it.
func decisionFailure(err error) (*ToolsCallResult, error) {
	var de *service.DecisionError
	if errors.As(err, &de) {
		if de.Code == service.DecisionIdentityRequired {
			return ErrorResult("IDENTITY_REQUIRED: set MTIX_AUTHOR_ID or configure author_id and restart the MCP server"), nil
		}
		return ErrorResult(string(de.Code)), nil
	}
	if errors.Is(err, model.ErrInvalidInput) {
		return ErrorResult("INVALID_INPUT"), nil
	}
	return nil, err
}

func jsonResult(v any) (*ToolsCallResult, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode decision result: %w", err)
	}
	return SuccessResult(string(raw)), nil
}

type decisionWriteOut struct {
	Different  bool   `json:"different,omitempty"`
	DecisionID string `json:"decision_id"`
	ShortID    string `json:"short_id"`
	EventID    string `json:"event_id"`
	State      string `json:"state,omitempty"`
	Idempotent bool   `json:"idempotent"`
	Saved      bool   `json:"saved,omitempty"`
	// Warnings is absent when there are none.
	Warnings []string `json:"warnings,omitempty"`
}

func writeOut(res service.DecisionResult) decisionWriteOut {
	return decisionWriteOut{Different: res.Repeat != nil && res.Repeat.Different, DecisionID: res.DecisionID, ShortID: service.DecisionShortID(res.DecisionID),
		EventID: res.EventID, State: string(res.State), Idempotent: res.Idempotent, Saved: res.CardUnavailable, Warnings: res.ToolWarnings()}
}

type decisionAnswerOut struct {
	At         *time.Time          `json:"at,omitempty"`
	ID         string              `json:"id"`
	Author     string              `json:"author"`
	Option     string              `json:"option,omitempty"`
	AnswerForm string              `json:"answer_form,omitempty"`
	InputValue string              `json:"input_value,omitempty"`
	Note       string              `json:"note,omitempty"`
	Decider    model.DecisionActor `json:"decider"`
	Channel    string              `json:"channel"`
	Status     string              `json:"status,omitempty"`
}

type decisionCardOut struct {
	KeyConflict          bool                      `json:"key_conflict"`
	UnsupportedEvents    bool                      `json:"unsupported_events"`
	ReopenedAfterRefusal bool                      `json:"reopened_after_refusal"`
	TicketMatchedByPath  bool                      `json:"ticket_matched_by_path"`
	Redacted             bool                      `json:"redacted"`
	Outcome              *model.DecisionOutcome    `json:"outcome,omitempty"`
	OutcomeEventID       string                    `json:"outcome_event_id,omitempty"`
	Withdrawn            *model.DecisionWithdraw   `json:"withdrawn,omitempty"`
	SupersededBy         []string                  `json:"superseded_by,omitempty"`
	ClosedBy             *service.DecisionClosedBy `json:"closed_by"`
	TicketDeleted        bool                      `json:"ticket_deleted"`
	NodeID               string                    `json:"node_id"`
	ID                   string                    `json:"id"`
	ShortID              string                    `json:"short_id"`
	State                string                    `json:"state"`
	Asker                string                    `json:"asker"`
	To                   string                    `json:"to"`
	Request              *model.DecisionRequest    `json:"request"`
	Answers              []decisionAnswerOut       `json:"answers"`
	Effective            string                    `json:"effective_answer,omitempty"`
	Invalid              string                    `json:"invalid_reason,omitempty"`
	RaisedAt             *time.Time                `json:"raised_at,omitempty"`
	OutcomeConflict      bool                      `json:"outcome_conflict"`
	DuplicateKeyConflict bool                      `json:"duplicate_key_conflict"`
	PinnedAnswer         string                    `json:"pinned_answer_id,omitempty"`
	*decisionViewerOut
}

type decisionViewerOut struct {
	NeedsUser               bool `json:"needs_user"`
	NeedsAttn               bool `json:"needs_attention"`
	AwaitingStale           bool `json:"awaiting_outcome_stale"`
	ClosedWithoutYourAnswer bool `json:"closed_without_your_answer"`
	AnsweredAsYouElsewhere  bool `json:"answered_as_you_elsewhere"`
	AnswerAfterWithdraw     bool `json:"answer_after_withdraw"`
	SetAside                bool `json:"set_aside"`
	TicketMissing           bool `json:"ticket_missing"`
	Rebuilding              bool `json:"rebuilding"`

	// The label beside answered_as_you_elsewhere (ADR-008 section 5.5).
	ViewFlagLabels map[string]string `json:"view_flag_labels,omitempty"`
}

func cardOut(v service.DecisionView) decisionCardOut {
	out := decisionCardOut{ID: v.ID, ShortID: v.ShortID, State: string(v.Card.State), Asker: v.Asker, To: v.To,
		Request: v.Request, Answers: []decisionAnswerOut{}, Effective: v.Card.EffectiveAnswer,
		Invalid: v.Card.InvalidReason, RaisedAt: v.RaisedAt}
	out.OutcomeConflict, out.DuplicateKeyConflict, out.PinnedAnswer = v.Card.OutcomeConflict, v.Card.DuplicateKeyConflict, v.Card.PinnedAnswerID
	out.KeyConflict = v.Card.KeyConflict
	out.UnsupportedEvents = v.Card.UnsupportedEvents
	out.ReopenedAfterRefusal = v.Card.ReopenedAfterRefusal
	out.TicketMatchedByPath = v.Card.TicketMatchedByPath
	out.Redacted = v.Card.Redacted
	closing := v.Closing()
	out.NodeID, out.TicketDeleted, out.ClosedBy = v.NodeID, v.Card.TicketDeleted, v.ClosedBy
	out.Outcome, out.Withdrawn, out.SupersededBy = closing.Outcome, closing.Withdrawn, closing.SupersededBy
	if closing.OutcomeEvent != nil {
		out.OutcomeEventID = closing.OutcomeEvent.ID
	}
	for _, a := range v.Answers {
		out.Answers = append(out.Answers, decisionAnswerOut{At: a.At, ID: a.ID, Author: a.Author, Option: a.Option, AnswerForm: a.Form,
			InputValue: a.InputValue, Note: a.Note, Decider: a.Decider, Channel: a.Channel, Status: a.Status})
	}
	if v.Flags != nil {
		f := v.Flags
		out.decisionViewerOut = &decisionViewerOut{ClosedWithoutYourAnswer: f.ClosedWithoutYourAnswer, AnsweredAsYouElsewhere: f.AnsweredAsYouElsewhere, AnswerAfterWithdraw: f.AnswerAfterWithdraw, SetAside: f.SetAside, TicketMissing: f.TicketMissing, Rebuilding: f.Rebuilding,
			ViewFlagLabels: service.ViewFlagLabels(f)}
		out.NeedsUser, out.NeedsAttn, out.AwaitingStale = v.Flags.NeedsUser, v.Flags.NeedsAttention, v.Flags.AwaitingOutcomeStale
	}
	return out
}

func parseDecisionFilter(args json.RawMessage) (service.DecisionFilter, error) {
	var p struct {
		To, Asker, Key, Category, Since, Cursor string
		State                                   *string
		Limit                                   int
	}
	if err := decodeStrictArgs(args, &p); err != nil {
		return service.DecisionFilter{}, err
	}
	f := service.DecisionFilter{Addressee: p.To, Asker: p.Asker, Key: p.Key, Category: p.Category, Limit: p.Limit, Cursor: p.Cursor}
	if p.Limit < 0 {
		return service.DecisionFilter{}, fmt.Errorf("negative limit: %w", model.ErrInvalidInput)
	}
	if p.State != nil {
		if !slices.Contains(service.DecisionStates(), service.DecisionState(*p.State)) {
			return service.DecisionFilter{}, fmt.Errorf("unknown decision state: %w", model.ErrInvalidInput)
		}
		f.State = *p.State
	}
	if p.Since != "" {
		t, err := time.Parse(time.RFC3339, p.Since)
		if err != nil {
			return service.DecisionFilter{}, fmt.Errorf("since must be RFC 3339: %w", model.ErrInvalidInput)
		}
		f.Since = t
	}
	return f, nil
}

func registerDecisionList(reg *ToolRegistry, svc *service.DecisionService, author string) {
	registerDecisionTool(reg, svc, ToolDef{
		Name:        "mtix_decision_list",
		Description: "List decisions, newest first, as cards. Filter by addressee (to), asker, state, key, category or since (RFC 3339). Pass next_cursor back as cursor for the next page.",
		InputSchema: SchemaObj{Type: "object", Properties: map[string]SchemaProp{
			"to":       {Type: "string", Description: "Only decisions addressed to this id"},
			"asker":    {Type: "string", Description: "Only decisions raised by this id"},
			"state":    {Type: "string", Description: fmt.Sprintf("One of %v", service.DecisionStates())},
			"key":      {Type: "string", Description: "Exact decision key"},
			"category": {Type: "string", Description: "Only this category"},
			"since":    {Type: "string", Description: "RFC 3339 time; only decisions raised at or after it"},
			"limit":    {Type: "integer", Description: "Page size (default 50, at most 200)"},
			"cursor":   {Type: "string", Description: "next_cursor from the previous page"},
		}},
	}, func(ctx context.Context, args json.RawMessage) (*ToolsCallResult, error) {
		f, err := parseDecisionFilter(args)
		if err != nil {
			return nil, err
		}
		page, err := svc.List(ctx, author, f)
		if err != nil {
			return decisionFailure(err)
		}
		cards := make([]decisionCardOut, 0, len(page.Views))
		for _, v := range page.Views {
			cards = append(cards, cardOut(v))
		}
		return jsonResult(struct {
			Decisions  []decisionCardOut `json:"decisions"`
			NextCursor string            `json:"next_cursor,omitempty"`
		}{cards, page.Next})
	})
}

func registerDecisionShow(reg *ToolRegistry, svc *service.DecisionService, author string) {
	registerDecisionTool(reg, svc, ToolDef{
		Name:        "mtix_decision_show",
		Description: "Show one decision card: state, request, every answer, outcome and attention flags. id is the d-xxxxxxxx short id or the full request event id.",
		InputSchema: SchemaObj{Type: "object", Properties: map[string]SchemaProp{
			"id": {Type: "string", Description: "Decision id (d-xxxxxxxx or full event id)"},
		}, Required: []string{"id"}},
	}, func(ctx context.Context, args json.RawMessage) (*ToolsCallResult, error) {
		var p struct {
			ID string `json:"id"`
		}
		if err := decodeStrictArgs(args, &p); err != nil {
			return nil, err
		}
		v, err := svc.Show(ctx, p.ID, author)
		if err != nil {
			return decisionFailure(err)
		}
		return jsonResult(cardOut(v))
	})
}

type decisionRaiseArgs struct {
	Ticket          string                        `json:"ticket"`
	To              string                        `json:"to"`
	RequestKey      string                        `json:"request_key"`
	Question        string                        `json:"question"`
	Context         string                        `json:"context"`
	Options         []model.DecisionOption        `json:"options"`
	Recommend       *model.DecisionRecommendation `json:"recommend"`
	Links           []model.DecisionLink          `json:"links"`
	Deadline        string                        `json:"deadline"`
	AnswerableBy    string                        `json:"answerable_by"`
	Answerers       []string                      `json:"answerers"`
	RequiresOutcome *bool                         `json:"requires_outcome"`
	Key             string                        `json:"key"`
	Category        string                        `json:"category"`
	Source          map[string]string             `json:"source"`
}

func registerDecisionRaise(reg *ToolRegistry, svc *service.DecisionService, author string) {
	registerDecisionTool(reg, svc, ToolDef{
		Name:        "mtix_decision_raise",
		Description: "Raise a decision on a ticket for a person or agent to answer. request_key makes a retry idempotent. Set answerable_by to \"any\" only when an agent may decide; otherwise a person must answer from a terminal. The answer arrives in your inbox.",
		InputSchema: SchemaObj{Type: "object", Properties: map[string]SchemaProp{
			"ticket":           {Type: "string", Description: "Ticket id the decision is about"},
			"to":               {Type: "string", Description: "Addressee id"},
			"request_key":      {Type: "string", Description: "Your idempotency key for this request"},
			"question":         {Type: "string", Description: "The question"},
			"context":          {Type: "string", Description: "Background the answerer needs"},
			"options":          {Type: "array", Description: "Options: {id, label, consequence?, input?, note_required?}; input needs type (text, finding_id, story_ref or url) and required (boolean)"},
			"recommend":        {Type: "object", Description: "{option, reason?}"},
			"links":            {Type: "array", Description: "Links: {kind, url, label?, required?, open_before_answer?}"},
			"deadline":         {Type: "string", Description: "UTC RFC 3339 deadline"},
			"answerable_by":    {Type: "string", Description: "user (default) or any"},
			"answerers":        {Type: "array", Description: "Extra ids allowed to answer"},
			"requires_outcome": {Type: "boolean", Description: "Whether you must record an outcome (default true)"},
			"key":              {Type: "string", Description: "Reuse this decision key with changed content and a new request_key to replace your current request"},

			"category": {Type: "string", Description: "Category, such as gate-2"},
			"source":   {Type: "object", Description: "Free source labels (string values)"},
		}, Required: []string{"ticket", "to", "request_key", "question"}},
	}, func(ctx context.Context, args json.RawMessage) (*ToolsCallResult, error) {
		var p decisionRaiseArgs
		if err := decodeStrictArgs(args, &p); err != nil {
			return nil, err
		}
		req := model.DecisionRequest{Asker: model.DecisionActor{Kind: decisionDeciderKind}, Question: p.Question, Context: p.Context, Options: p.Options, Recommend: p.Recommend,
			Links: p.Links, Deadline: p.Deadline, AnswerableBy: p.AnswerableBy, Answerers: p.Answerers, Key: p.Key,
			Category: p.Category, Source: p.Source}
		res, err := svc.Raise(ctx, service.RaiseRequest{Author: author, TicketID: p.Ticket, To: p.To,
			RequestKey: p.RequestKey, Request: req, RequiresOutcome: p.RequiresOutcome})
		if err != nil {
			return decisionFailure(err)
		}
		return jsonResult(writeOut(res))
	})
}

func registerDecisionAnswer(reg *ToolRegistry, svc *service.DecisionService, author string) {
	registerDecisionTool(reg, svc, ToolDef{
		Name:        "mtix_decision_answer",
		Description: "Answer a decision as an agent. Allowed only when the decision is answerable_by \"any\"; a decision for a person is refused with USER_CHANNEL_REQUIRED. You cannot answer your own decision.",
		InputSchema: SchemaObj{Type: "object", Properties: map[string]SchemaProp{
			"id":           {Type: "string", Description: "Decision id (d-xxxxxxxx or full event id)"},
			"option":       {Type: "string", Description: "Chosen option id (omit for a free-text decision or an own answer)"},
			"own_answer":   {Type: "boolean", Description: "Answer in your own words (note) instead of a listed option; approves no listed option"},
			"input_value":  {Type: "string", Description: "Input the option asks for"},
			"note":         {Type: "string", Description: "Free text; required when the option or decision asks for it"},
			"request_key":  {Type: "string", Description: "Your idempotency key for this answer"},
			"opened_links": {Type: "array", Description: "Zero-based integer indexes of the links you opened"},
		}, Required: []string{"id", "request_key"}},
	}, func(ctx context.Context, args json.RawMessage) (*ToolsCallResult, error) {
		var p struct {
			ID          string `json:"id"`
			Option      string `json:"option"`
			OwnAnswer   bool   `json:"own_answer"`
			InputValue  string `json:"input_value"`
			Note        string `json:"note"`
			RequestKey  string `json:"request_key"`
			OpenedLinks []int  `json:"opened_links"`
		}
		if err := decodeStrictArgs(args, &p); err != nil {
			return nil, err
		}
		res, err := svc.Answer(ctx, service.AnswerRequest{Ref: p.ID, Author: author, RequestKey: p.RequestKey, OwnAnswer: p.OwnAnswer,
			Answer: model.DecisionAnswer{Option: p.Option, InputValue: p.InputValue, Note: p.Note,
				Decider: model.DecisionActor{Kind: decisionDeciderKind}, Channel: decisionChannel, OpenedLinks: p.OpenedLinks}})
		if err != nil {
			return decisionFailure(err)
		}
		return jsonResult(writeOut(res))
	})
}

func registerDecisionOutcome(reg *ToolRegistry, svc *service.DecisionService, author string) {
	registerDecisionTool(reg, svc, ToolDef{
		Name:        "mtix_decision_outcome",
		Description: "Record what you did with an answer, as the asker: result applied (with an optional receipt) or refused (with a refusal). Name the answer you acted on in answer; for a CONFLICTED card name the chosen answer in resolve_conflict.",
		InputSchema: SchemaObj{Type: "object", Properties: map[string]SchemaProp{
			"id":               {Type: "string", Description: "Decision id"},
			"request_key":      {Type: "string", Description: "Your idempotency key for this outcome"},
			"answer":           {Type: "string", Description: "Event id of the answer you acted on"},
			"result":           {Type: "string", Description: "applied or refused"},
			"seen_answers":     {Type: "array", Description: "Event ids of the answers you saw"},
			"receipt":          {Type: "object", Description: "{ledger?, run?, seq?, hash?, kind?, at?}"},
			"refusal":          {Type: "object", Description: "{text, code?}"},
			"resolve_conflict": {Type: "string", Description: "Chosen answer event id when applying a CONFLICTED card"},
		}, Required: []string{"id", "request_key", "answer", "result"}},
	}, func(ctx context.Context, args json.RawMessage) (*ToolsCallResult, error) {
		var p struct {
			ID              string                 `json:"id"`
			RequestKey      string                 `json:"request_key"`
			Answer          string                 `json:"answer"`
			Result          string                 `json:"result"`
			SeenAnswers     []string               `json:"seen_answers"`
			Receipt         *model.DecisionReceipt `json:"receipt"`
			Refusal         *model.DecisionRefusal `json:"refusal"`
			ResolveConflict string                 `json:"resolve_conflict"`
		}
		if err := decodeStrictArgs(args, &p); err != nil {
			return nil, err
		}
		res, err := svc.Outcome(ctx, service.OutcomeRequest{Ref: p.ID, Author: author, RequestKey: p.RequestKey,
			Answer: p.Answer, Result: p.Result, SeenAnswers: p.SeenAnswers, Receipt: p.Receipt, Refusal: p.Refusal,
			ResolveConflict: p.ResolveConflict})
		if err != nil {
			return decisionFailure(err)
		}
		return jsonResult(writeOut(res))
	})
}

func registerDecisionWithdraw(reg *ToolRegistry, svc *service.DecisionService, author string) {
	registerDecisionTool(reg, svc, ToolDef{
		Name:        "mtix_decision_withdraw",
		Description: "Withdraw your own decision. reason_code says why; answered_elsewhere also needs elsewhere {channel, decider{kind}, receipt?}.",
		InputSchema: SchemaObj{Type: "object", Properties: map[string]SchemaProp{
			"id":          {Type: "string", Description: "Decision id"},
			"request_key": {Type: "string", Description: "Your idempotency key for this withdrawal"},
			"reason_code": {Type: "string", Description: "Reason code"},
			"reason":      {Type: "string", Description: "Free-text reason"},
			"elsewhere":   {Type: "object", Description: "For answered_elsewhere: {channel, decider, receipt?}"},
		}, Required: []string{"id", "request_key", "reason_code"}},
	}, func(ctx context.Context, args json.RawMessage) (*ToolsCallResult, error) {
		var p struct {
			ID         string                   `json:"id"`
			RequestKey string                   `json:"request_key"`
			ReasonCode string                   `json:"reason_code"`
			Reason     string                   `json:"reason"`
			Elsewhere  *model.DecisionElsewhere `json:"elsewhere"`
		}
		if err := decodeStrictArgs(args, &p); err != nil {
			return nil, err
		}
		res, err := svc.Withdraw(ctx, service.WithdrawRequest{Ref: p.ID, Author: author, RequestKey: p.RequestKey,
			Withdraw: model.DecisionWithdraw{ReasonCode: p.ReasonCode, Reason: p.Reason, Elsewhere: p.Elsewhere}})
		if err != nil {
			return decisionFailure(err)
		}
		return jsonResult(writeOut(res))
	})
}

// Registration without a board is used for discovery. Only a live service
// may handle requests. Reject undeclared top-level keys before struct decoding,
// which otherwise accepts differently capitalized field names.
func registerDecisionTool(reg *ToolRegistry, svc *service.DecisionService, def ToolDef, handle ToolHandler) {
	reg.Register(def, func(ctx context.Context, args json.RawMessage) (*ToolsCallResult, error) {
		if svc == nil {
			return ErrorResult("DECISIONS_UNAVAILABLE"), nil
		}
		if len(args) == 0 {
			args = json.RawMessage("{}")
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(args, &fields); err != nil || fields == nil {
			return nil, fmt.Errorf("expected decision arguments object: %w", model.ErrInvalidInput)
		}
		if _, supplied := fields["supersedes"]; supplied && def.Name == "mtix_decision_raise" {
			return nil, fmt.Errorf("%s: %w", service.DecisionSupersedesHint, model.ErrInvalidInput)
		}
		if !validDecisionArguments(args) {
			return nil, fmt.Errorf("expected decision arguments object: %w", model.ErrInvalidInput)
		}
		if result, err := checkDecisionToolFields(def, fields); err != nil || result != nil {
			return result, err
		}
		return handle(ctx, args)
	})
}

// Unknown and null fields are argument errors. A missing required field
// instead returns a tool result, in the order declared by the schema.
func checkDecisionToolFields(def ToolDef, fields map[string]json.RawMessage) (*ToolsCallResult, error) {
	for name, value := range fields {
		if _, ok := def.InputSchema.Properties[name]; !ok || string(value) == "null" {
			return nil, fmt.Errorf("invalid decision argument: %w", model.ErrInvalidInput)
		}
	}
	for _, name := range def.InputSchema.Required {
		if len(fields[name]) == 0 || string(fields[name]) == `""` {
			return ErrorResult("INVALID_INPUT: missing " + name), nil
		}
	}
	return nil, nil
}
