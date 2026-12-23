// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"strings"

	"github.com/hyper-swe/mtix/internal/model"
)

// asAsker loads the card and runs the checks shared by outcome and withdraw:
// identity, retry key and "only the asker".
func (s *DecisionService) asAsker(ctx context.Context, ref, author, key, kind string) (loaded, *DecisionResult, error) {
	if err := requireDecisionIdentity(author); err != nil {
		return loaded{}, nil, err
	}
	l, err := s.loadForWrite(ctx, ref, author)
	if err != nil {
		return loaded{}, nil, err
	}
	if author != l.asker() {
		return loaded{}, nil, decisionFail(DecisionNotAsker, "", "only the asker %q can write an %s", l.asker(), kind)
	}
	prior, err := s.retried(ctx, author, key, kind, l)
	return l, prior, err
}

// Outcome writes the asker's applied or refused outcome (ADR-008 section 3.4).
// A concurrent write to the card redoes every check (MTIX-219.46).
func (s *DecisionService) Outcome(ctx context.Context, r OutcomeRequest) (DecisionResult, error) {
	return s.fenced("decision "+r.Ref, func() (DecisionResult, error) { return s.outcomeOnce(ctx, r) })
}

func (s *DecisionService) outcomeOnce(ctx context.Context, r OutcomeRequest) (DecisionResult, error) {
	l, prior, err := s.asAsker(ctx, r.Ref, r.Author, r.RequestKey, "outcome")
	if prior != nil {
		return *prior, nil
	}
	if err != nil {
		return DecisionResult{}, err
	}
	err = l.closedErr()
	if err != nil {
		return DecisionResult{}, err
	}
	if _, ok := l.validAnswers()[r.Answer]; !ok {
		return DecisionResult{}, decisionFail(DecisionInvalidInput, "name an answer from: mtix decisions show", "answer %q is not a valid answer to this decision", r.Answer)
	}
	p, done, err := l.outcomePayload(r)
	if err != nil {
		return DecisionResult{}, err
	}
	if done != nil {
		return *done, nil
	}
	raw, err := fixedPayload(model.DecisionHeader{V: 1, Kind: "outcome", RequestKey: r.RequestKey}, l.rec.ID, p, r.Author)
	if err != nil {
		return DecisionResult{}, err
	}
	w := DecisionWrite{Author: r.Author, To: l.answerAuthor(r.Answer),
		Build: func(DecisionBuild) (DecisionBuilt, error) {
			return DecisionBuilt{Payload: raw, Body: outcomeBody(l, r)}, nil
		}}
	return s.write(ctx, l, w, "outcome")
}

// outcomePayload builds the outcome payload for the requested result. A repeat
// of an already applied answer returns that earlier outcome as done instead.
func (l loaded) outcomePayload(r OutcomeRequest) (model.DecisionPayload, *DecisionResult, error) {
	var p model.DecisionPayload
	switch r.Result {
	case "applied":
		// A receipt records a gate-class action; an own answer approves none.
		if r.Receipt != nil && l.answerForm(l.validAnswers()[r.Answer].option) == AnswerFormOwn {
			return p, nil, decisionFail(DecisionInvalidInput, "raise the decision again", "an own answer cannot carry a receipt")
		}
		done, err := l.checkApplied(r)
		if err != nil {
			return p, nil, err
		}
		if done != "" {
			return p, &DecisionResult{EventID: done, DecisionID: l.rec.ID, State: l.card.State, Idempotent: true}, nil
		}
		p.DecisionOutcome = &model.DecisionOutcome{Answer: r.Answer, Result: "applied", Receipt: r.Receipt}
	case "refused":
		out, err := l.refusedOutcome(r)
		if err != nil {
			return p, nil, err
		}
		p.DecisionOutcome = out
	default:
		return p, nil, decisionFail(DecisionInvalidInput, "use applied or refused", "result %q is not applied or refused", r.Result)
	}
	return p, nil, nil
}

// refusedOutcome validates and shapes a refused outcome; seen defaults to the
// refused answer itself.
func (l loaded) refusedOutcome(r OutcomeRequest) (*model.DecisionOutcome, error) {
	if l.card.State == DecisionApplied {
		return nil, decisionFail(DecisionAppliedCode, "", "decision is already applied")
	}
	if r.Refusal == nil || strings.TrimSpace(r.Refusal.Text) == "" {
		return nil, decisionFail(DecisionInvalidInput, "give the refusal text", "a refusal needs text")
	}
	seen := r.SeenAnswers
	if len(seen) == 0 {
		seen = []string{r.Answer}
	}
	return &model.DecisionOutcome{Answer: r.Answer, SeenAnswers: seen, Result: "refused", Refusal: r.Refusal}, nil
}

func outcomeBody(l loaded, r OutcomeRequest) string {
	return "Outcome of your answer to decision " + DecisionShortID(l.rec.ID) + ": " + r.Result + ". Confirm with: mtix decisions show " + DecisionShortID(l.rec.ID) + " --json"
}

// checkApplied refuses applying over another pin or an unresolved conflict. A
// repeat of the pinned answer returns the earlier outcome's id.
func (l loaded) checkApplied(r OutcomeRequest) (string, error) {
	if l.card.State == DecisionApplied {
		if l.card.PinnedAnswerID != r.Answer {
			return "", decisionFail(DecisionAppliedCode, "", "decision is already applied to another answer")
		}
		for i := range l.rec.Events {
			e := &l.rec.Events[i]
			if e.Author == l.asker() && e.Payload.DecisionOutcome != nil && e.Payload.Result == "applied" && e.Payload.Answer == r.Answer {
				return e.ID, nil
			}
		}
	}
	if l.card.State == DecisionConflicted && r.ResolveConflict != r.Answer {
		return "", decisionFail(DecisionConflictedCode, "pass --resolve-conflict <answer>", "answers conflict; name the chosen answer")
	}
	if r.ResolveConflict != "" && r.ResolveConflict != r.Answer {
		return "", decisionFail(DecisionInvalidInput, "", "resolve-conflict must name the applied answer")
	}
	return "", nil
}

// Withdraw writes the asker's withdraw. answered_elsewhere is allowed only
// while the card is open or conflicted (a write-time check, never a fold rule).
// A concurrent write to the card redoes every check (MTIX-219.46).
func (s *DecisionService) Withdraw(ctx context.Context, r WithdrawRequest) (DecisionResult, error) {
	return s.fenced("decision "+r.Ref, func() (DecisionResult, error) { return s.withdrawOnce(ctx, r) })
}

func (s *DecisionService) withdrawOnce(ctx context.Context, r WithdrawRequest) (DecisionResult, error) {
	l, prior, err := s.asAsker(ctx, r.Ref, r.Author, r.RequestKey, "withdraw")
	if err != nil || prior != nil {
		if prior != nil {
			return *prior, nil
		}
		return DecisionResult{}, err
	}
	switch l.card.State {
	case DecisionWithdrawn:
		return DecisionResult{EventID: l.eventOf("withdraw"), DecisionID: l.rec.ID, State: l.card.State, Idempotent: true}, nil
	case DecisionApplied:
		return DecisionResult{}, decisionFail(DecisionAppliedCode, "", "decision is already applied")
	}
	if c := l.closedCode(); c != "" {
		return DecisionResult{}, l.closedErr()
	}
	wd := r.Withdraw
	if wd.ReasonCode == "" {
		wd.ReasonCode = "other"
	}
	if wd.ReasonCode == "answered_elsewhere" {
		if wd.Elsewhere == nil || wd.Elsewhere.Channel == "" || wd.Elsewhere.Decider.Kind == "" {
			return DecisionResult{}, decisionFail(DecisionInvalidInput, "", "answered_elsewhere needs the channel and decider kind")
		}
		if st := l.card.State; st != DecisionOpen && st != DecisionConflicted {
			return DecisionResult{}, decisionFail(DecisionConflict, "", "decision is %s; answered_elsewhere needs an open or conflicted card", st)
		}
	}
	raw, err := fixedPayload(model.DecisionHeader{V: 1, Kind: "withdraw", RequestKey: r.RequestKey}, l.rec.ID, model.DecisionPayload{DecisionWithdraw: &wd}, r.Author)
	if err != nil {
		return DecisionResult{}, err
	}
	body := "Decision " + DecisionShortID(l.rec.ID) + " withdrawn (" + wd.ReasonCode + ")."
	w := DecisionWrite{Author: r.Author, To: l.req.To,
		Build: func(DecisionBuild) (DecisionBuilt, error) { return DecisionBuilt{Payload: raw, Body: body}, nil }}
	return s.write(ctx, l, w, "withdraw")
}

func (l loaded) eventOf(kind string) string {
	for i := range l.rec.Events {
		if e := &l.rec.Events[i]; e.Author == l.asker() && e.Payload.Kind == kind {
			return e.ID
		}
	}
	return ""
}
