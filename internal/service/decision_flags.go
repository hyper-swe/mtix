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

// UnconfirmedAnswerFlag is the wire name of AnsweredAsYouElsewhere, and
// UnconfirmedAnswerLabel its text for a person (ADR-008 section 5.5): it says
// what is known and does not claim that somebody else answered.
const (
	UnconfirmedAnswerFlag  = "answered_as_you_elsewhere"
	UnconfirmedAnswerLabel = "answered under your id; local origin not confirmed"
)

// ViewFlagLabels maps the flag names that carry a label to it; nil when none
// is set.
func ViewFlagLabels(f *DecisionFlags) map[string]string {
	if f == nil || !f.AnsweredAsYouElsewhere {
		return nil
	}
	return map[string]string{UnconfirmedAnswerFlag: UnconfirmedAnswerLabel}
}

// DecisionAnswerView is the per-answer detail for CONFLICTED cards. Status is
// pinned, agreeing, conflicting, refused, or empty for a valid answer that
// the fold does not count.
type DecisionAnswerView struct {
	ID, Author, Option, InputValue, Note string
	Form                                 string // answer_form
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
		out = append(out, DecisionAnswerView{ID: e.ID, Author: e.Author, Option: v.option, InputValue: v.input, Note: v.note, Form: l.answerForm(v.option),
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
	f.SetAside, f.NeedsAttention = l.ackFlags(viewer, f.NeedsUser)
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
	switch l.card.State {
	case DecisionWithdrawn, DecisionApplied:
		return l.firstClosingFact()
	case DecisionSuperseded:
		var earliest time.Time
		found := false
		for _, source := range l.card.SupersededBy {
			if seen, ok := l.rec.FirstSeen[source]; ok && (!found || seen.Before(earliest)) {
				earliest, found = seen, true
			}
		}
		return earliest, found
	case DecisionInvalid:
		if l.card.InvalidReason == "ticket_deleted" && l.rec.DeleteSeen != nil {
			return *l.rec.DeleteSeen, true
		}
	}
	return time.Time{}, false
}

func (l loaded) firstClosingFact() (time.Time, bool) {
	var earliest time.Time
	found := false
	for _, id := range l.closingFacts() {
		if seen, ok := l.rec.FirstSeen[id]; ok && (!found || seen.Before(earliest)) {
			earliest, found = seen, true
		}
	}
	return earliest, found
}

// closingFacts lists the asker's events that made the card withdrawn or applied.
func (l loaded) closingFacts() []string {
	set := canonicalDecisions(l.rec.Events)
	var ids []string
	for _, e := range l.rec.Events {
		if e.Author != l.asker() || e.invalidReason() != "" || set.resolve(e.Payload.Target) != l.rec.ID {
			continue
		}
		if l.card.State == DecisionWithdrawn {
			if e.Payload.DecisionWithdraw == nil {
				continue
			}
		} else if o := e.Payload.DecisionOutcome; o == nil || o.Result != "applied" || set.resolve(o.Answer) != l.card.PinnedAnswerID {
			continue
		}
		ids = append(ids, e.ID)
	}
	return ids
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

func (l loaded) redacted(id string) bool {
	return slices.ContainsFunc(l.rec.Events, func(e DecisionFoldEvent) bool { return e.ID == id && e.Redacted })
}

// yours: written on this replica under the viewer's id and confirmed by its
// proof against what the journal holds now (MTIX-219.54).
func (l loaded) yours(answerID, viewer string) bool {
	proof, ok := l.rec.LocalProofs[answerID]
	if !ok || l.rec.LocalWrites[answerID] != viewer || l.req.DecodeErr != nil || l.req.PayloadSHA256 == "" {
		return false
	}
	for i := range l.rec.Events {
		if e := &l.rec.Events[i]; e.ID == answerID {
			return e.Author == viewer && e.DecodeErr == nil && e.PayloadSHA256 != "" &&
				proof.DecisionSHA256 == e.PayloadSHA256 && proof.RequestSHA256 == l.req.PayloadSHA256
		}
	}
	return false
}

// elsewhere reports a valid answer under the viewer's id that this replica did
// not write, and whether an answer of the viewer, written here, came after the
// withdraw (ADR-008 section 5.5).
func (l loaded) elsewhere(viewer string) (elsewhere, afterWithdraw bool) {
	withdraw := ""
	if l.card.State == DecisionWithdrawn {
		withdraw = l.minEvent(func(e *DecisionFoldEvent) bool { return e.Payload.DecisionWithdraw != nil })
	}
	for id := range l.validAnswers() {
		// A redacted answer raises no flag of its own (test 28).
		if l.answerAuthor(id) != viewer || l.redacted(id) {
			continue
		}
		if !l.yours(id, viewer) {
			elsewhere = true // not confirmed, so it is not your late answer either
			continue
		}
		afterWithdraw = afterWithdraw || (withdraw != "" && id > withdraw)
	}
	return elsewhere, afterWithdraw
}

func (s *DecisionService) needsUser(l loaded) bool {
	if s.cfg.MaxRefusals == nil || s.cfg.MaxRefusals() <= 0 {
		return false
	}
	n := 0
	set := canonicalDecisions(l.rec.Events)
	for _, e := range set.members {
		if e.invalidReason() == "" && set.resolve(e.Payload.Target) == l.rec.ID && e.Author == l.asker() && e.Payload.DecisionOutcome != nil && e.Payload.Result == "refused" {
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
func (l loaded) ackFlags(viewer string, needsUser bool) (setAside, needsAttention bool) {
	held := func(kind string, latest time.Time) bool {
		var at time.Time
		found := false
		for _, a := range l.rec.Acks {
			if a.By == viewer && a.Kind == kind && (!found || a.At.After(at)) {
				at, found = a.At, true
			}
		}
		return found && !latest.After(at)
	}
	switch l.card.State {
	case DecisionOpen, DecisionAnswered, DecisionConflicted:
		setAside = held("set_aside", l.latestSeen())
	}
	needsAttention = (needsUser || l.card.OutcomeConflict || l.card.DuplicateKeyConflict) && !held("attention", l.attentionSeen(needsUser))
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

// attentionSeen excludes activity unrelated to a current attention cause.
// In particular a retry with the same payload is not another refusal.
func (l loaded) attentionSeen(escalated bool) time.Time {
	set := canonicalDecisions(l.rec.Events)
	var latest time.Time
	first := map[string]time.Time{}
	for _, raw := range l.rec.Events {
		id := set.resolve(raw.ID)
		if t, ok := l.rec.FirstSeen[raw.ID]; ok && (first[id].IsZero() || t.Before(first[id])) {
			first[id] = t
		}
	}
	valid := l.validAnswers()
	for _, e := range set.members {
		target := set.resolve(e.Payload.Target)
		if target != l.rec.ID && e.ID != l.rec.ID {
			continue
		}
		duplicate := l.card.DuplicateKeyConflict && set.collisions[decisionGroup{e.Author, e.Payload.RequestKey}]
		if !duplicate && !l.attentionOutcome(e, set, valid, escalated) {
			continue
		}
		if seen := first[e.ID]; seen.After(latest) {
			latest = seen
		}
	}
	return latest
}

func (l loaded) attentionOutcome(e *DecisionFoldEvent, set decisionSet, valid map[string]decisionAnswerValue, escalated bool) bool {
	if e.Author != l.asker() || e.invalidReason() != "" {
		return false
	}
	if e.Payload.DecisionWithdraw != nil {
		return l.card.OutcomeConflict
	}
	o := e.Payload.DecisionOutcome
	if o == nil {
		return false
	}
	if o.Result == "refused" {
		return escalated || l.card.OutcomeConflict && slices.ContainsFunc(o.SeenAnswers, func(id string) bool { return set.resolve(id) == l.card.PinnedAnswerID })
	}
	_, ok := valid[set.resolve(o.Answer)]
	return l.card.OutcomeConflict && ok && o.Result == "applied"
}
