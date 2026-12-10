// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
)

// DecisionFlags are the per-viewer presentation flags of ADR-008 section 3.4.
// They are computed outside the fold and never change state.
type DecisionFlags struct {
	ClosedWithoutYourAnswer, AnsweredAsYouElsewhere, AnswerAfterWithdraw bool
	NeedsUser, SetAside, NeedsAttention, AwaitingOutcomeStale            bool
	TicketMissing, Rebuilding                                            bool
}

// DecisionAnswerView is the per-answer detail for CONFLICTED cards. Status is
// pinned, agreeing, conflicting, refused, or empty for a valid answer that
// the fold does not count.
type DecisionAnswerView struct {
	ID, Author, Option, InputValue, Note string
	Decider                              model.DecisionActor
	Channel                              string
	At                                   *time.Time
	Status                               string
}

// decisionEventMillis returns the UUIDv7 millisecond of an event id. Event
// ids are chosen by clients, so it is display data only (ADR-008 note on
// raised_at).
func decisionEventMillis(id string) (int64, bool) {
	hex := strings.ReplaceAll(id, "-", "")
	if len(hex) != 32 || hex[12] != '7' {
		return 0, false
	}
	ms, err := strconv.ParseInt(hex[:12], 16, 64)
	if err != nil {
		return 0, false
	}
	return ms, true
}

func decisionEventTime(id string) *time.Time {
	ms, ok := decisionEventMillis(id)
	if !ok {
		return nil
	}
	t := time.UnixMilli(ms).UTC()
	return &t
}

func (l loaded) answerViews() []DecisionAnswerView {
	var out []DecisionAnswerView
	valid := l.validAnswers()
	for i := range l.rec.Events {
		e := &l.rec.Events[i]
		v, ok := valid[e.ID]
		if !ok {
			continue
		}
		a := e.Payload.DecisionAnswer
		out = append(out, DecisionAnswerView{ID: e.ID, Author: e.Author, Option: v.option, InputValue: v.input, Note: v.note,
			Decider: a.Decider, Channel: a.Channel, At: decisionEventTime(e.ID), Status: l.answerStatus(e.ID)})
	}
	slices.SortFunc(out, func(a, b DecisionAnswerView) int { return compareStrings(a.ID, b.ID) })
	return out
}

func (l loaded) answerStatus(id string) string {
	switch {
	case l.card.PinnedAnswerID == id:
		return "pinned"
	case slices.Contains(l.card.RefusedAnswers, id):
		return "refused"
	case slices.Contains(l.card.AgreeingAnswers, id):
		return "agreeing"
	case slices.Contains(l.card.ConflictingAnswers, id):
		return "conflicting"
	}
	return ""
}

func (s *DecisionService) flags(l loaded, viewer string) *DecisionFlags {
	if viewer == "" {
		return nil
	}
	f := &DecisionFlags{TicketMissing: l.rec.TicketMissing, Rebuilding: l.rec.Rebuilding}
	f.ClosedWithoutYourAnswer = l.closedWithoutYou(viewer)
	f.AnsweredAsYouElsewhere, f.AnswerAfterWithdraw = l.elsewhere(viewer)
	f.NeedsUser = s.needsUser(l)
	f.SetAside, f.NeedsAttention = l.ackFlags(viewer)
	f.AwaitingOutcomeStale = s.awaitingStale(l)
	return f
}

// minEvent returns the minimum id among asker events matching keep.
func (l loaded) minEvent(keep func(*DecisionFoldEvent) bool) string {
	best := ""
	for i := range l.rec.Events {
		e := &l.rec.Events[i]
		if e.Author == l.asker() && keep(e) && (best == "" || e.ID < best) {
			best = e.ID
		}
	}
	return best
}

// closingSeen is when this replica first saw the event that closed the card.
func (l loaded) closingSeen() (time.Time, bool) {
	var id string
	switch l.card.State {
	case DecisionWithdrawn:
		id = l.minEvent(func(e *DecisionFoldEvent) bool { return e.Payload.DecisionWithdraw != nil })
	case DecisionSuperseded:
		id = l.minEvent(func(e *DecisionFoldEvent) bool {
			return e.ID != l.rec.ID && e.Payload.DecisionRequest != nil && slices.Contains(e.Payload.Supersedes, l.rec.ID)
		})
	case DecisionApplied:
		id = l.minEvent(func(e *DecisionFoldEvent) bool {
			return e.Payload.DecisionOutcome != nil && e.Payload.Result == "applied" && e.Payload.Answer == l.card.PinnedAnswerID
		})
	case DecisionInvalid:
		if l.card.InvalidReason == "ticket_deleted" && l.rec.DeleteSeen != nil {
			return *l.rec.DeleteSeen, true
		}
	}
	t, ok := l.rec.FirstSeen[id]
	return t, ok && id != ""
}

func (l loaded) closedWithoutYou(viewer string) bool {
	req := l.req.Payload.DecisionRequest
	if req == nil || (req.AnswerableBy != "user" && req.AnswerableBy != "") || l.rec.BaselineAt == nil {
		return false
	}
	if viewer != l.req.To && !slices.Contains(req.Answerers, viewer) {
		return false
	}
	if l.card.State == DecisionApplied && l.yours(l.card.PinnedAnswerID, viewer) {
		return false
	}
	seen, ok := l.closingSeen()
	if !ok || !seen.After(*l.rec.BaselineAt) {
		return false
	}
	for _, a := range l.rec.Acks {
		if a.By == viewer && a.Kind == "closed" {
			return false
		}
	}
	return true
}

// yours: written on this replica under the viewer's id (decision_local_writes).
func (l loaded) yours(answerID, viewer string) bool {
	return answerID != "" && l.answerAuthor(answerID) == viewer && l.rec.LocalWrites[answerID] == viewer
}

func (l loaded) elsewhere(viewer string) (elsewhere, afterWithdraw bool) {
	withdraw := ""
	if l.card.State == DecisionWithdrawn {
		withdraw = l.minEvent(func(e *DecisionFoldEvent) bool { return e.Payload.DecisionWithdraw != nil })
	}
	for id := range l.validAnswers() {
		if l.answerAuthor(id) != viewer {
			continue
		}
		elsewhere = elsewhere || l.rec.LocalWrites[id] != viewer
		afterWithdraw = afterWithdraw || (withdraw != "" && id > withdraw)
	}
	return elsewhere, afterWithdraw
}

func (s *DecisionService) needsUser(l loaded) bool {
	if s.cfg.MaxRefusals == nil || s.cfg.MaxRefusals() <= 0 {
		return false
	}
	n := 0
	for i := range l.rec.Events {
		e := &l.rec.Events[i]
		if e.Author == l.asker() && e.Payload.DecisionOutcome != nil && e.Payload.Result == "refused" {
			n++
		}
	}
	return n >= s.cfg.MaxRefusals()
}

// latestSeen is the newest first_seen among the card's events.
func (l loaded) latestSeen() time.Time {
	var latest time.Time
	for i := range l.rec.Events {
		if t := l.rec.FirstSeen[l.rec.Events[i].ID]; t.After(latest) {
			latest = t
		}
	}
	return latest
}

// ackFlags: an ack holds only while no newer event arrived (first_seen > acked_at).
func (l loaded) ackFlags(viewer string) (setAside, needsAttention bool) {
	held := func(kind string) bool {
		var at time.Time
		found := false
		for _, a := range l.rec.Acks {
			if a.By == viewer && a.Kind == kind && (!found || a.At.After(at)) {
				at, found = a.At, true
			}
		}
		return found && !l.latestSeen().After(at)
	}
	switch l.card.State {
	case DecisionOpen, DecisionAnswered, DecisionConflicted:
		setAside = held("set_aside")
	}
	needsAttention = (l.card.OutcomeConflict || l.card.DuplicateKeyConflict) && !held("attention")
	return setAside, needsAttention
}

func (s *DecisionService) awaitingStale(l loaded) bool {
	req := l.req.Payload.DecisionRequest
	if l.card.State != DecisionAnswered || req == nil || !req.RequiresOutcome {
		return false
	}
	days := 3
	if s.cfg.AwaitingOutcomeDays != nil && s.cfg.AwaitingOutcomeDays() > 0 {
		days = s.cfg.AwaitingOutcomeDays()
	}
	seen, ok := l.rec.FirstSeen[l.card.EffectiveAnswer]
	return ok && s.cfg.Now().Sub(seen) > time.Duration(days)*24*time.Hour
}
