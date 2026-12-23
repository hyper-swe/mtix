// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/hyper-swe/mtix/internal/model"
)

// Answer writes an answer (ADR-008 sections 4.4, 5.3). Every refusal happens
// before any write, and the request's inbox ack rides the same transaction.
// A concurrent write to the card redoes every check (MTIX-219.46).
func (s *DecisionService) Answer(ctx context.Context, r AnswerRequest) (DecisionResult, error) {
	if err := requireDecisionIdentity(r.Author); err != nil {
		return DecisionResult{}, err
	}
	return s.fenced("decision "+r.Ref, func() (DecisionResult, error) { return s.answerOnce(ctx, r) })
}

func (s *DecisionService) answerOnce(ctx context.Context, r AnswerRequest) (DecisionResult, error) {
	l, err := s.loadForWrite(ctx, r.Ref, r.Author)
	if err != nil {
		return DecisionResult{}, err
	}
	err = l.checkConfirmation(r.Confirmed)
	if err != nil {
		return DecisionResult{}, err
	}
	prior, err := s.retried(ctx, r.Author, r.RequestKey, "answer", l)
	if prior != nil {
		// A rewrite can reuse the event id between the snapshot and key
		// lookup. Retry the journal read once, checking the key both times.
		if result, matchErr := l.repeatedAnswer(*prior, r, true); matchErr == nil {
			return result, nil
		}
		l, err = s.loadByID(ctx, prior.DecisionID)
		if err != nil {
			return DecisionResult{}, err
		}
		prior.State = l.card.State
		return l.repeatedAnswer(*prior, r, true)
	}
	if err != nil {
		return DecisionResult{}, err
	}
	value, err := checkAnswerable(l, r)
	if err != nil {
		return DecisionResult{}, err
	}
	own, err := l.ownAnswer(r.Author, value)
	if err != nil {
		return DecisionResult{}, err
	}
	if own != "" {
		res := DecisionResult{EventID: own, DecisionID: l.rec.ID, State: l.card.State, Idempotent: true}
		return l.repeatedAnswer(res, r, false)
	}
	return s.writeAnswer(ctx, l, r)
}

// checkConfirmation verifies that the caller confirmed this exact request.
func (l loaded) checkConfirmation(v *DecisionView) error {
	if v == nil {
		return nil
	}
	if v.ID != l.rec.ID || v.requestBody == "" || v.requestBody != l.rec.requestBody || v.Asker != l.asker() || v.NodeID != l.rec.NodeID {
		return staleConfirmation()
	}
	return nil
}

// A fresh-key duplicate has already passed ownAnswer's normalized comparison.
// A key replay returns the earlier result even if the submitted fields differ.
func (l loaded) repeatedAnswer(res DecisionResult, r AnswerRequest, replay bool) (DecisionResult, error) {
	for i := range l.rec.Events {
		e := &l.rec.Events[i]
		if e.ID != res.EventID || e.Author != r.Author || e.Payload.Target != res.DecisionID || e.Payload.DecisionAnswer == nil || e.DecodeErr != nil {
			continue
		}
		if replay && e.Payload.RequestKey != r.RequestKey {
			continue
		}
		stored, sent := e.Payload.DecisionAnswer, r.Answer
		different := replay && (stored.Option != sent.Option || stored.InputValue != sent.InputValue ||
			stored.Note != sent.Note || !slices.Equal(stored.OpenedLinks, sent.OpenedLinks))
		res.Repeat = &AnswerRepeat{Event: *e, KeyReplay: replay, Different: different}
		return res, nil
	}
	return DecisionResult{}, decisionFail(DecisionInvalidInput, "look again with mtix decisions show", "earlier answer unavailable in this snapshot")
}

// checkAnswerable runs every refusal that precedes an answer write: closed or
// applied card, authority, then content. It returns the normalised value.
func checkAnswerable(l loaded, r AnswerRequest) (decisionAnswerValue, error) {
	if err := l.closedErr(); err != nil {
		return decisionAnswerValue{}, err
	}
	if l.card.State == DecisionApplied {
		return decisionAnswerValue{}, decisionFail(DecisionAppliedCode, "", "decision %s is already applied", DecisionShortID(l.rec.ID))
	}
	// Rechecked on every fence retry, after key replay. Answers made on
	// another board copy can still arrive by sync and conflict (ADR-008).
	if r.OnlyOpen && l.card.State != DecisionOpen {
		return decisionAnswerValue{}, l.answeredElsewhere()
	}
	if err := checkAnswerAuthority(l, r); err != nil {
		return decisionAnswerValue{}, err
	}
	return checkAnswerContent(l, r.Answer, r.OwnAnswer)
}

// writeAnswer builds the answer payload and writes it with the request's ack.
func (s *DecisionService) writeAnswer(ctx context.Context, l loaded, r AnswerRequest) (DecisionResult, error) {
	p := model.DecisionPayload{DecisionAnswer: &r.Answer}
	raw, err := fixedPayload(model.DecisionHeader{V: 1, Kind: "answer", RequestKey: r.RequestKey}, l.rec.ID, p, r.Author)
	if err != nil {
		return DecisionResult{}, err
	}
	body := fmt.Sprintf("Answer to your decision %s: %s; decider %s (%s, declared); channel %s. Confirm with: mtix decisions show %s --json",
		DecisionShortID(l.rec.ID), l.mailChoice(r.Answer.Option), r.Author, r.Answer.Decider.Kind, r.Answer.Channel, DecisionShortID(l.rec.ID))
	w := DecisionWrite{Author: r.Author, To: l.asker(), AckAgent: r.Author, AckEvent: l.rec.ID, RequestSHA256: l.req.PayloadSHA256,
		Build: func(DecisionBuild) (DecisionBuilt, error) { return DecisionBuilt{Payload: raw, Body: body}, nil }}
	if v := r.Confirmed; v != nil {
		w.CheckRequest = func(author, node, body string) error {
			if author != v.Asker || node != v.NodeID || body != v.requestBody {
				return staleConfirmation()
			}
			return nil
		}
	}
	return s.write(ctx, l, w, "answer")
}

// Answer forms (the answer_form display field). The form has no effect on
// state: a listed option, plain text on a card without options, or an own
// answer on a card that lists options (MTIX-219.76).
const (
	AnswerFormOption   = "option"
	AnswerFormFreeText = "free_text"
	AnswerFormOwn      = "own"
)

func (l loaded) answerForm(option string) string {
	switch {
	case option != "":
		return AnswerFormOption
	case l.req.Payload.DecisionRequest == nil || len(l.req.Payload.Options) == 0:
		return AnswerFormFreeText
	}
	return AnswerFormOwn
}

// mailChoice says in the asker's mail line what was chosen. It never carries
// the note.
func (l loaded) mailChoice(option string) string {
	switch l.answerForm(option) {
	case AnswerFormOwn:
		return "own answer, none of the listed options"
	case AnswerFormFreeText:
		return "free text"
	}
	return "option " + option
}

func staleConfirmation() error {
	return decisionFail(DecisionInvalidInput, "look again with mtix decisions show", "decision changed; look again before answering")
}

// staleConfirmationConflict refuses a write whose request changed after it
// was validated (MTIX-219.54).
func staleConfirmationConflict() error {
	return decisionFail(DecisionConflict, "look again with mtix decisions show", "decision changed; look again before answering")
}

// isUserChannel reports the channels a person answers through (ADR-008 5.2).
func isUserChannel(c string) bool {
	return c == "cli-tty" || c == "web" || strings.HasPrefix(c, "frontend:")
}

func checkAnswerAuthority(l loaded, r AnswerRequest) error {
	req := l.req.Payload.DecisionRequest
	switch {
	case r.Author == l.asker():
		return decisionFail(DecisionSelfAnswer, "answer as the addressee", "the asker %q cannot answer its own decision", r.Author)
	case r.Author != l.req.To && !stringIn(r.Author, req.Answerers):
		return decisionFail(DecisionNotAnAnswerer, "", "%q is not the addressee or a listed answerer", r.Author)
	}
	switch r.Answer.Decider.Kind {
	case "user":
		if !isUserChannel(r.Answer.Channel) {
			return decisionFail(DecisionUserChannel, "answer from a terminal or the web view", "channel %q is not a user channel", r.Answer.Channel)
		}
	case "agent":
		if req.AnswerableBy != "any" {
			return decisionFail(DecisionUserChannel, "a person must answer", "this decision is answerable by a user only")
		}
	default:
		return decisionFail(DecisionInvalidInput, "", "decider kind %q is not user or agent", r.Answer.Decider.Kind)
	}
	if strings.HasPrefix(r.Answer.Channel, "frontend:") && r.Answer.Attestation == nil {
		return decisionFail(DecisionAttestation, "", "a front-end answer needs an attestation")
	}
	return nil
}

// checkAnswerContent validates links, option, input and note, and returns the
// normalised answer value used for duplicate detection.
func checkAnswerContent(l loaded, a model.DecisionAnswer, ownAnswer bool) (decisionAnswerValue, error) {
	req := l.req.Payload.DecisionRequest
	if err := checkLinksOpened(req.Links, a.OpenedLinks); err != nil {
		return decisionAnswerValue{}, err
	}
	input, ierr := NormalizeDecisionText(a.InputValue)
	note, nerr := NormalizeDecisionText(a.Note)
	if ierr != nil || nerr != nil {
		return decisionAnswerValue{}, decisionFail(DecisionInvalidInput, "", "answer text cannot be normalised")
	}
	if err := checkOwnAnswer(len(req.Options) > 0, ownAnswer, a); err != nil {
		return decisionAnswerValue{}, err
	}
	if note == "" && len(req.Options) == 0 {
		return decisionAnswerValue{}, decisionFail(DecisionNoteRequired, "", "a free-text decision needs a note")
	}
	if note == "" && a.Option == "" {
		return decisionAnswerValue{}, decisionFail(DecisionNoteRequired, "", "an own answer needs a note")
	}
	if err := checkOptionNeeds(req.Options, a.Option, input, note); err != nil {
		return decisionAnswerValue{}, err
	}
	if err := ValidateDecisionAnswer(l.req.Payload, model.DecisionPayload{DecisionAnswer: &a}); err != nil {
		return decisionAnswerValue{}, decisionFail(DecisionInvalidInput, "", "%v", err)
	}
	return decisionAnswerValue{option: a.Option, input: input, note: note}, nil
}

// CheckOwnAnswer runs the own-answer input rules against a previewed card, so
// a prompt never asks a person to confirm what Answer then refuses. Answer
// checks them again.
func CheckOwnAnswer(v DecisionView, own bool, a model.DecisionAnswer) error {
	if v.Request == nil {
		return nil
	}
	if err := checkOwnAnswer(len(v.Request.Options) > 0, own, a); err != nil {
		return err
	}
	if note, err := NormalizeDecisionText(a.Note); own && err == nil && note == "" {
		return decisionFail(DecisionNoteRequired, "", "an own answer needs a note")
	}
	return nil
}

// checkOwnAnswer holds the input rules of MTIX-219.76. On a card with options
// an answer without one must say that it is an own answer, so a lost option
// field never becomes an answer.
func checkOwnAnswer(listed, own bool, a model.DecisionAnswer) error {
	switch {
	case own && (a.Option != "" || a.InputValue != ""):
		return decisionFail(DecisionInvalidInput, "send the words as the note", "an own answer takes no option and no input value")
	case own && !listed:
		return decisionFail(DecisionInvalidInput, "answer with the note alone", "this decision lists no options")
	case listed && !own && a.Option == "":
		return decisionFail(DecisionInvalidInput, "choose an option, or say that this is your own answer", "no option chosen")
	}
	return nil
}

// checkLinksOpened refuses an answer while a link marked open-before-answer is unopened.
func checkLinksOpened(links []model.DecisionLink, opened []int) error {
	for i, link := range links {
		if link.OpenBeforeAnswer && !containsInt(opened, i) {
			return decisionFail(DecisionLinkNotOpened, "open the link, then answer", "link %d must be opened before answering", i)
		}
	}
	return nil
}

// checkOptionNeeds refuses a chosen option whose required input or note is empty.
func checkOptionNeeds(options []model.DecisionOption, chosen, input, note string) error {
	for _, o := range options {
		if o.ID != chosen {
			continue
		}
		if o.Input != nil && o.Input.Required && input == "" {
			return decisionFail(DecisionInputRequired, "", "option %q needs an input value", o.ID)
		}
		if o.NoteRequired && note == "" {
			return decisionFail(DecisionNoteRequired, "", "option %q needs a note", o.ID)
		}
	}
	return nil
}

func containsInt(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// ownAnswer implements the duplicate rule of ADR-008 section 4.4: the same
// value by the same author is idempotent; a different value while the card is
// answered is CONFLICT. A refused answer no longer counts.
func (l loaded) ownAnswer(author string, v decisionAnswerValue) (string, error) {
	refused := make(map[string]bool)
	for _, id := range l.card.RefusedAnswers {
		refused[id] = true
	}
	for id, have := range l.validAnswers() {
		if refused[id] || l.answerAuthor(id) != author {
			continue
		}
		if have == v {
			return id, nil
		}
		return "", decisionFail(DecisionConflict, "", "you already answered this decision differently")
	}
	return "", nil
}

func (l loaded) answerAuthor(id string) string {
	for i := range l.rec.Events {
		if l.rec.Events[i].ID == id {
			return l.rec.Events[i].Author
		}
	}
	return ""
}

func (l loaded) answeredElsewhere() error {
	for _, e := range l.rec.Events {
		if e.ID != l.card.EffectiveAnswer && !slices.Contains(l.card.ConflictingAnswers, e.ID) {
			continue
		}
		if a := e.Payload.DecisionAnswer; a != nil && e.DecodeErr == nil && !e.Redacted {
			choice := a.Option
			switch l.answerForm(choice) {
			case AnswerFormOwn:
				choice = "own answer"
			case AnswerFormFreeText:
				choice = "free text"
			}
			return decisionFail(DecisionConflict, "", "answered elsewhere by %s: %s", e.Author, choice)
		}
	}
	return decisionFail(DecisionConflict, "", "answered elsewhere")
}
