// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"regexp"
	"strings"

	"github.com/hyper-swe/mtix/internal/model"
)

// DecisionSession is the human identity an adapter bound at session mint
// (ADR-008 sections 5.5, 6.2 and 9.2): the cookie's bound id on the web route,
// the front end's bound id on the front-end route. Adapters using the session
// methods supply neither an answer author nor a viewer separately. The
// adapters (MTIX-219.18 and MTIX-219.19) own minting, the cookie, the secret
// and SESSION_REQUIRED; they hand the service the bound id they stored.
type DecisionSession struct {
	id, channel string
}

// Proposed registration grammar, pending agreement with the front-end
// registry. Validate the whole channel without normalizing its name.
var decisionFrontendChannel = regexp.MustCompile(`^frontend:[a-z0-9][a-z0-9._-]{0,31}$`)

// BindSession binds a human id to a channel for the life of one session.
// The id must be an identity (never empty or cli, ADR-008 section 5.1) and the
// channel is web or frontend:<name> (section 5.2). Returns IDENTITY_REQUIRED
// or INVALID_INPUT.
func (s *DecisionService) BindSession(id, channel string) (*DecisionSession, error) {
	if err := requireDecisionIdentity(id); err != nil {
		return nil, err
	}
	if channel != "web" && !decisionFrontendChannel.MatchString(channel) {
		return nil, decisionFail(DecisionInvalidInput, "", "session channel %q is not web or frontend:<name>", channel)
	}
	return &DecisionSession{id: id, channel: channel}, nil
}

// ID is the bound human id. A nil session has none.
func (d *DecisionSession) ID() string {
	if d == nil {
		return ""
	}
	return d.id
}

// Channel is the bound channel. A nil session has none.
func (d *DecisionSession) Channel() string {
	if d == nil {
		return ""
	}
	return d.channel
}

// SessionAnswer is an answer on a session route. It deliberately has no author,
// decider or channel: the session supplies all three (ADR-008 section 9.2).
type SessionAnswer struct {
	Ref, RequestKey, Option, InputValue, Note string
	OwnAnswer                                 bool
	OpenedLinks                               []int
	Evidence                                  model.DecisionEvidence
	Attestation                               *model.DecisionAttestation // front-end channel only
}

// AnswerAs writes the answer as the session's bound id with decider kind
// user. The web channel carries no attestation; a front-end channel needs one
// (ATTESTATION_REQUIRED). A nil session is refused with IDENTITY_REQUIRED
// before anything is written. Every other rule is Answer's.
func (s *DecisionService) AnswerAs(ctx context.Context, sess *DecisionSession, a SessionAnswer) (DecisionResult, error) {
	if sess == nil {
		return DecisionResult{}, errNoSession()
	}
	ans := model.DecisionAnswer{Option: a.Option, InputValue: a.InputValue, Note: a.Note, OpenedLinks: a.OpenedLinks,
		Decider: model.DecisionActor{Kind: "user"}, Channel: sess.channel, Evidence: a.Evidence}
	if strings.HasPrefix(sess.channel, "frontend:") {
		ans.Attestation = a.Attestation
	}
	return s.Answer(ctx, AnswerRequest{Ref: a.Ref, Author: sess.id, RequestKey: a.RequestKey, Answer: ans, OwnAnswer: a.OwnAnswer})
}

// ShowAs returns one card with the flags computed for the session's bound id.
// A nil session omits the per-viewer flags.
func (s *DecisionService) ShowAs(ctx context.Context, sess *DecisionSession, ref string) (DecisionView, error) {
	return s.Show(ctx, ref, sess.ID())
}

// ListAs returns one page with the flags computed for the session's bound id;
// the cursor is bound to that viewer. A nil session omits the flags.
func (s *DecisionService) ListAs(ctx context.Context, sess *DecisionSession, f DecisionFilter) (DecisionPage, error) {
	return s.List(ctx, sess.ID(), f)
}

// AckClosedAs acknowledges a closed card under the session's bound id.
func (s *DecisionService) AckClosedAs(ctx context.Context, sess *DecisionSession, ref string) error {
	if sess == nil {
		return errNoSession()
	}
	return s.AckClosed(ctx, ref, sess.id)
}

// AckAttentionAs acknowledges a needs-attention card under the bound id.
func (s *DecisionService) AckAttentionAs(ctx context.Context, sess *DecisionSession, ref string) error {
	if sess == nil {
		return errNoSession()
	}
	return s.AckAttention(ctx, ref, sess.id)
}

// SetAsideAs sets a card aside under the session's bound id.
func (s *DecisionService) SetAsideAs(ctx context.Context, sess *DecisionSession, ref string) error {
	if sess == nil {
		return errNoSession()
	}
	return s.SetAside(ctx, ref, sess.id)
}

func errNoSession() error {
	return decisionFail(DecisionIdentityRequired, "open a session as the person answering", "no bound session identity")
}
