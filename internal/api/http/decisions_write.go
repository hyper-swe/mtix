// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// maxDecisionBody bounds a decision request body; the wire payload is capped
// at 64 KiB canonical (decision-wire-v1), so twice that is generous.
const maxDecisionBody = 128 << 10

var errTrailingJSON = errors.New("data after the JSON value")

// decodeOneJSON decodes exactly one JSON value into dst. It refuses unknown
// members and anything but white space after the value, a stray closing
// bracket included.
func decodeOneJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errTrailingJSON
	}
	return nil
}

// decodeStrict reads one JSON object, refusing unknown members and trailing
// data (ADR-008 section 9.2: the answer body is exact).
func decodeStrict(c *gin.Context, dst any) error {
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxDecisionBody))
	if err != nil {
		return decisionBadBody("request body is unreadable or too large")
	}
	if decodeOneJSON(raw, dst) != nil {
		return decisionBadBody("request body must be one JSON object with only the documented members")
	}
	return nil
}

// askerAuthor is the author of raise, outcome and withdraw: the bound id, or
// the X-Agent-ID of a local non-browser caller. The service refuses an empty
// or cli author (IDENTITY_REQUIRED).
func askerAuthor(c *gin.Context) (string, error) {
	if p := decisionPrincipal(c); p != nil {
		if p.Route == DecisionRouteFrontend {
			return "", &DecisionAPIError{Status: http.StatusForbidden, Code: codeNotAllowedViaFront,
				Msg: "this route is not available through a front-end token"}
		}
		return p.ID, nil
	}
	return c.GetHeader("X-Agent-ID"), nil
}

// requirePrincipal returns the bound id for the cookie-route mutations.
func requirePrincipal(c *gin.Context) (*DecisionPrincipal, error) {
	p := decisionPrincipal(c)
	if p == nil {
		return nil, &DecisionAPIError{Status: http.StatusUnauthorized, Code: codeSessionRequired,
			Msg: "a web answer session is required", Fix: "run mtix decisions open"}
	}
	return p, nil
}

// decisionHint asks subscribers to revalidate locally. The general event
// stream carries neither the card identity nor any viewer or answer data.
func (s *Server) decisionHint(c *gin.Context) {
	if d, ok := c.Writer.(*decisionDelivery); ok {
		d.hint = true
		return
	}
	if err := s.wsHub.Broadcast(c.Request.Context(), service.Event{Type: "decision.changed", Timestamp: s.clock().UTC()}); err != nil {
		s.logger.Debug("decision hint unavailable")
	}
}

func (s *Server) writeDecisionResult(c *gin.Context, r service.DecisionResult, err error) {
	if err != nil {
		handleDecisionError(c, err)
		return
	}
	if !r.Idempotent {
		s.decisionHint(c)
	}
	body := gin.H{"id": r.DecisionID, "event_id": r.EventID,
		"state": string(r.State), "idempotent": r.Idempotent}
	if warnings := r.ToolWarnings(); warnings != nil {
		body["warnings"] = warnings
	}
	c.JSON(decisionStatusOK(r), body)
}

type answerBody struct {
	Option      string   `json:"option"`
	OwnAnswer   bool     `json:"own_answer"`
	Note        string   `json:"note"`
	InputValue  string   `json:"input_value"`
	RequestKey  string   `json:"request_key"`
	OpenedLinks []string `json:"opened_links"`
}

// linkIndexes maps the opened link urls to indexes into the request's links
// (the wire records indexes). A url the card does not carry is invalid input.
func (s *Server) linkIndexes(c *gin.Context, ref viewerRef, urls []string) ([]int, error) {
	if len(urls) == 0 {
		return nil, nil
	}
	v, err := s.readerFor(c).Show(c.Request.Context(), ref.id, ref.viewer)
	if err != nil {
		return nil, err
	}
	var idx []int
	seen := make(map[int]bool)
	for _, u := range urls {
		found := false
		if v.Request != nil {
			for i, l := range v.Request.Links {
				if l.URL == u {
					found = true
					if !seen[i] {
						idx = append(idx, i)
						seen[i] = true
					}
				}
			}
		}
		if !found {
			return nil, decisionBadBody("opened_links names a link the card does not carry")
		}
	}
	return idx, nil
}

type viewerRef struct{ id, viewer string }

// decisionAnswer serves POST /api/v1/decisions/{id}/answers. The author is the
// bound id; decider and channel come from the route, never from the body.
func (s *Server) decisionAnswer(c *gin.Context) {
	p, err := requirePrincipal(c)
	if err != nil {
		handleDecisionError(c, err)
		return
	}
	var b answerBody
	err = decodeStrict(c, &b)
	if err != nil {
		handleDecisionError(c, err)
		return
	}
	links, err := s.linkIndexes(c, viewerRef{c.Param("id"), p.ID}, b.OpenedLinks)
	if err != nil {
		handleDecisionError(c, err)
		return
	}
	ans := model.DecisionAnswer{Option: b.Option, InputValue: b.InputValue, Note: b.Note, OpenedLinks: links,
		Decider: model.DecisionActor{Kind: p.Kind}, Channel: p.Channel}
	if p.Route == DecisionRouteFrontend {
		att, aerr := parseAttestation(c.GetHeader("X-Mtix-Attestation"))
		if aerr != nil {
			handleDecisionError(c, aerr)
			return
		}
		ans.Attestation = att
	}
	r, err := s.writerFor(c).Answer(c.Request.Context(), service.AnswerRequest{
		Ref: c.Param("id"), Author: p.ID, RequestKey: b.RequestKey, Answer: ans, OwnAnswer: b.OwnAnswer})
	if err != nil || r.Idempotent {
		s.writeDecisionResult(c, r, err)
		return
	}
	if d, ok := c.Writer.(*decisionDelivery); ok {
		d.receipt = &r
	}
	s.decisionHint(c)
	if r.CardUnavailable {
		savedAnswerNotice(c, r)
		return
	}
	v, err := s.readerFor(c).Show(c.Request.Context(), r.DecisionID, p.ID)
	if err != nil {
		savedAnswerNotice(c, r)
		return
	}
	card := s.buildDecisionResource(v)
	card.Now = rfc3339(s.clock())
	c.JSON(http.StatusCreated, card)
}

// parseAttestation reads the X-Mtix-Attestation header, a JSON object
// {frontend, user, clicked_at} that the consumer server generates. A missing
// header leaves the attestation nil and the service answers
// ATTESTATION_REQUIRED.
func parseAttestation(h string) (*model.DecisionAttestation, error) {
	if h == "" {
		return nil, nil
	}
	var a model.DecisionAttestation
	if decodeOneJSON([]byte(h), &a) != nil {
		return nil, decisionBadBody("X-Mtix-Attestation must be a JSON object {frontend, user, clicked_at}")
	}
	return &a, nil
}

type raiseBody struct {
	TicketID        string `json:"ticket_id"`
	To              string `json:"to"`
	RequestKey      string `json:"request_key"`
	RequiresOutcome *bool  `json:"requires_outcome"`
	// Shadow the stored field so even an explicit null is distinguishable
	// from omission. Only the writer derives replacement IDs.
	Request struct {
		model.DecisionRequest
		Supersedes json.RawMessage `json:"supersedes"`
	} `json:"request"`
}

// decisionRaise serves POST /api/v1/decisions.
func (s *Server) decisionRaise(c *gin.Context) {
	author, err := askerAuthor(c)
	var b raiseBody
	if err == nil {
		err = decodeStrict(c, &b)
	}
	if err != nil {
		handleDecisionError(c, err)
		return
	}
	if b.Request.Supersedes != nil {
		handleDecisionError(c, decisionBadBody(service.DecisionSupersedesHint))
		return
	}
	r, err := s.decisionWrites.Raise(c.Request.Context(), service.RaiseRequest{Author: author, TicketID: b.TicketID,
		To: b.To, RequestKey: b.RequestKey, Request: b.Request.DecisionRequest, RequiresOutcome: b.RequiresOutcome})
	s.writeDecisionResult(c, r, err)
}

type outcomeBody struct {
	Answer          string                 `json:"answer"`
	Result          string                 `json:"result"`
	RequestKey      string                 `json:"request_key"`
	SeenAnswers     []string               `json:"seen_answers"`
	Receipt         *model.DecisionReceipt `json:"receipt"`
	Refusal         *model.DecisionRefusal `json:"refusal"`
	ResolveConflict string                 `json:"resolve_conflict"`
}

// decisionOutcome serves POST /api/v1/decisions/{id}/outcomes.
func (s *Server) decisionOutcome(c *gin.Context) {
	author, err := askerAuthor(c)
	var b outcomeBody
	if err == nil {
		err = decodeStrict(c, &b)
	}
	if err != nil {
		handleDecisionError(c, err)
		return
	}
	r, err := s.decisionWrites.Outcome(c.Request.Context(), service.OutcomeRequest{Ref: c.Param("id"), Author: author,
		RequestKey: b.RequestKey, Answer: b.Answer, Result: b.Result, SeenAnswers: b.SeenAnswers,
		Receipt: b.Receipt, Refusal: b.Refusal, ResolveConflict: b.ResolveConflict})
	s.writeDecisionResult(c, r, err)
}

type withdrawBody struct {
	RequestKey string                   `json:"request_key"`
	ReasonCode string                   `json:"reason_code"`
	Reason     string                   `json:"reason"`
	Elsewhere  *model.DecisionElsewhere `json:"elsewhere"`
}

// decisionWithdraw serves POST /api/v1/decisions/{id}/withdraw.
func (s *Server) decisionWithdraw(c *gin.Context) {
	author, err := askerAuthor(c)
	var b withdrawBody
	if err == nil {
		err = decodeStrict(c, &b)
	}
	if err != nil {
		handleDecisionError(c, err)
		return
	}
	r, err := s.decisionWrites.Withdraw(c.Request.Context(), service.WithdrawRequest{Ref: c.Param("id"), Author: author,
		RequestKey: b.RequestKey, Withdraw: model.DecisionWithdraw{ReasonCode: b.ReasonCode, Reason: b.Reason, Elsewhere: b.Elsewhere}})
	s.writeDecisionResult(c, r, err)
}

// ackHandler builds a local-acknowledgement route: the bound id is the viewer.
func (s *Server) ackHandler(do func(DecisionWriter, *gin.Context, string, string) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		p, err := requirePrincipal(c)
		if err == nil {
			err = do(s.writerFor(c), c, c.Param("id"), p.ID)
		}
		if err != nil {
			handleDecisionError(c, err)
			return
		}
		s.decisionHint(c)
		c.JSON(http.StatusOK, gin.H{"id": c.Param("id"), "acknowledged": true})
	}
}

func (s *Server) decisionAckClosed(c *gin.Context) {
	s.ackHandler(func(a DecisionWriter, c *gin.Context, ref, who string) error {
		return a.AckClosed(c.Request.Context(), ref, who)
	})(c)
}

func (s *Server) decisionAckAttention(c *gin.Context) {
	s.ackHandler(func(a DecisionWriter, c *gin.Context, ref, who string) error {
		return a.AckAttention(c.Request.Context(), ref, who)
	})(c)
}

func (s *Server) decisionSetAside(c *gin.Context) {
	s.ackHandler(func(a DecisionWriter, c *gin.Context, ref, who string) error {
		return a.SetAside(c.Request.Context(), ref, who)
	})(c)
}

func savedAnswerNotice(c *gin.Context, r service.DecisionResult) {
	var body decisionErrorBody
	body.Error.Code = "INTERNAL_ERROR"
	body.Error.Message = "Answer saved, but the updated card is unavailable."
	body.Error.Fix = "Refresh the card or repeat the same answer with the same request key."
	c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
		"error": body.Error, "saved": true, "id": r.DecisionID, "event_id": r.EventID,
	})
}
