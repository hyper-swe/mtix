// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// Human output prints stored text only through format.SafeLine / SafeBlock, so
// an id, question, note or option label cannot carry a control, escape or
// bidirectional character (MTIX-187.7, ADR-008 section 6 hostile tests). The
// --json shape keeps the exact stored value.

const questionWidth = 60

func stateWord(s service.DecisionState) string { return strings.ToUpper(string(s)) }

// ageText renders an elapsed time as 1d3h, 2h14m, 6m or 30s; "-" when unknown.
func ageText(since *time.Time, now time.Time) string {
	if since == nil {
		return "-"
	}
	return spanText(now.Sub(*since))
}

func spanText(d time.Duration) string {
	d = max(d, 0)
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd%dh", int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour))
	case d >= time.Hour:
		return fmt.Sprintf("%dh%dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
	case d >= time.Minute:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	return fmt.Sprintf("%ds", int(d/time.Second))
}

// deadlineOf parses the request deadline; ok is false when there is none.
func deadlineOf(v service.DecisionView) (time.Time, bool) {
	if v.Request == nil || v.Request.Deadline == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, v.Request.Deadline)
	return t, err == nil
}

func openState(s service.DecisionState) bool {
	return s == service.DecisionOpen || s == service.DecisionAnswered || s == service.DecisionConflicted
}

func overdue(v service.DecisionView, now time.Time) bool {
	d, ok := deadlineOf(v)
	return ok && openState(v.Card.State) && now.After(d)
}

// dueText is OVERDUE, the time left, or "-" without a deadline or when closed.
func dueText(v service.DecisionView, now time.Time) string {
	d, ok := deadlineOf(v)
	switch {
	case !ok || !openState(v.Card.State):
		return "-"
	case now.After(d):
		return "OVERDUE"
	}
	return spanText(d.Sub(now))
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "\u2026"
}

func ticketText(v service.DecisionView) string {
	if v.NodeID == "" {
		return "-"
	}
	return format.SafeLine(v.NodeID)
}

// listText prints the table of ADR-008 section 2.4 and its footer.
func listText(w io.Writer, views []service.DecisionView, now time.Time, foot listFooter) {
	if len(views) > 0 {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tSTATE\tAGE\tDUE\tFROM\tTICKET\tQUESTION")
		for i := range views {
			v := &views[i]
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", v.ShortID, stateWord(v.Card.State), ageText(v.RaisedAt, now),
				dueText(*v, now), format.SafeLine(v.Asker), ticketText(*v), questionCell(*v))
		}
		_ = tw.Flush()
	} else {
		fmt.Fprintln(w, "No decisions.")
	}
	foot.print(w)
}

func questionCell(v service.DecisionView) string {
	q := ""
	if v.Request != nil {
		q = truncateRunes(format.SafeLine(v.Request.Question), questionWidth)
	}
	if v.Card.State == service.DecisionAnswered && v.Request != nil && v.Request.RequiresOutcome {
		q += " (awaiting outcome)"
	}
	if v.Flags != nil {
		if names := viewFlagNames(v.Flags); len(names) > 0 {
			q += " [" + flagWords(names) + "]"
		}
	}
	return q
}

// listFooter holds the counts printed under the table.
type listFooter struct {
	Attention                     []string
	Open, ClosedUnacked, SetAside int
	For                           string
}

func (f listFooter) print(w io.Writer) {
	if len(f.Attention) > 0 {
		fmt.Fprintln(w, "Needs attention:", strings.Join(f.Attention, ", "))
	}
	line := fmt.Sprintf("%d open", f.Open)
	if f.For != "" {
		line += " for " + format.SafeLine(f.For)
	}
	if f.ClosedUnacked > 0 {
		line += fmt.Sprintf(" \u00b7 %d closed without your answer (mtix decisions list --closed-unacked)", f.ClosedUnacked)
	}
	if f.SetAside > 0 {
		line += fmt.Sprintf(" \u00b7 %d set aside", f.SetAside)
	}
	fmt.Fprintln(w, line+" · history: mtix decisions history")
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func answerWho(r *model.DecisionRequest) string {
	if r.AnswerableBy == "any" {
		return "agent answer allowed"
	}
	return "user answer required"
}

// shortEvent renders an event id for display. It is the full id: answer ids
// share a long time prefix, and 'outcome --answer' needs a distinguishing one.
func shortEvent(id string) string { return format.SafeLine(id) }

func historyStates() []service.DecisionState {
	return []service.DecisionState{service.DecisionAnswered, service.DecisionApplied,
		service.DecisionWithdrawn, service.DecisionSuperseded, service.DecisionInvalid}
}

func historyTime(t *time.Time) string {
	if t == nil {
		return "unknown"
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func historyText(w io.Writer, views []service.DecisionView) {
	if len(views) == 0 {
		fmt.Fprintln(w, "No decision history.")
	}
	for i := range views {
		v := &views[i]
		kind := ""
		if v.Request != nil {
			kind = v.Request.Asker.Kind
		}
		fmt.Fprintf(w, "%s  %s  %s  %s (%s, declared)  %s\n", format.SafeLine(v.ShortID),
			stateWord(v.Card.State), historyTime(v.RaisedAt), format.SafeLine(v.Asker),
			format.SafeLine(orDefault(kind, "unknown")), questionCell(*v))
		for _, a := range v.Answers {
			fmt.Fprintf(w, "  Answer: %s (%s, %s, declared) %s  %s [%s]\n", format.SafeLine(a.Author),
				format.SafeLine(a.Decider.Kind), format.SafeLine(a.Channel), historyTime(a.At),
				format.SafeLine(answerWord(a)), format.SafeLine(orDefault(a.Status, "valid")))
		}
	}
}

// answerWord names what an answer chose, for show and the lists.
func answerWord(a service.DecisionAnswerView) string {
	if a.Form == service.AnswerFormOwn {
		return "own answer"
	}
	return orDefault(a.Option, "free text")
}
