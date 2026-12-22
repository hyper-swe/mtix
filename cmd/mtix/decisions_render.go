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
	Open, ClosedUnacked, SetAside int
	For                           string
}

func (f listFooter) print(w io.Writer) {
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
	fmt.Fprintln(w, line)
}

// showText prints one card (ADR-008 section 2.4).
func showText(w io.Writer, v service.DecisionView, now time.Time) {
	req := v.Request
	if req == nil {
		req = &model.DecisionRequest{}
	}
	head := fmt.Sprintf("%s  %s", v.ShortID, stateWord(v.Card.State))
	if v.RaisedAt != nil {
		head += fmt.Sprintf("  asked %s (%s)", v.RaisedAt.Format(time.RFC3339), ageText(v.RaisedAt, now))
	}
	if req.Deadline != "" {
		head += "  deadline " + format.SafeLine(req.Deadline)
	}
	fmt.Fprintln(w, head)
	fmt.Fprintf(w, "Question:  %s\n", format.SafeLine(req.Question))
	fmt.Fprintf(w, "From:      %s (%s, declared)\n", format.SafeLine(v.Asker), format.SafeLine(orDefault(req.Asker.Kind, "agent")))
	fmt.Fprintf(w, "To:        %s (%s)\n", format.SafeLine(v.To), answerWho(req))
	fmt.Fprintf(w, "Ticket:    %s\n", ticketText(v))
	showLinks(w, req.Links)
	if req.Context != "" {
		fmt.Fprintf(w, "Context:   %s\n", indentBlock(format.SafeBlock(req.Context)))
	}
	showDecisionOptions(w, req)
	showState(w, v)
	fmt.Fprintf(w, "Answer:    mtix decisions answer %s --option %s [--input-value \"...\"] [--note \"...\"]\n", v.ShortID, firstOption(req))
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

func firstOption(r *model.DecisionRequest) string {
	if len(r.Options) == 0 {
		return "<option>"
	}
	return format.SafeLine(r.Options[0].ID)
}

func indentBlock(s string) string { return strings.ReplaceAll(s, "\n", "\n           ") }

func showLinks(w io.Writer, links []model.DecisionLink) {
	for i, l := range links {
		label := "Links:    "
		if i > 0 {
			label = "          "
		}
		req := ""
		if l.Required {
			req = " (required)"
		}
		if l.OpenBeforeAnswer {
			req += " (open before answering)"
		}
		fmt.Fprintf(w, "%s * %s%s  %s\n", label, format.SafeLine(l.Kind), req, format.SafeLine(l.URL))
	}
}

func showDecisionOptions(w io.Writer, r *model.DecisionRequest) {
	if len(r.Options) == 0 {
		fmt.Fprintln(w, "Options:   none (free-text answer: use --note)")
		return
	}
	fmt.Fprintln(w, "Options:")
	for _, o := range r.Options {
		line := "  " + format.SafeLine(o.ID)
		if o.Label != "" {
			line += "  " + format.SafeLine(o.Label)
		}
		if o.Consequence != "" {
			line += "  -- " + format.SafeLine(o.Consequence)
		}
		if r.Recommend != nil && r.Recommend.Option == o.ID {
			line += fmt.Sprintf("  [recommended: %q]", format.SafeLine(r.Recommend.Reason))
		}
		if o.Input != nil {
			line += fmt.Sprintf("  [input: %s%s]", format.SafeLine(o.Input.Type), map[bool]string{true: ", required"}[o.Input.Required])
		}
		if o.NoteRequired {
			line += "  [note required]"
		}
		fmt.Fprintln(w, line)
	}
}

// showState prints flags, answers, the outcome and the withdraw.
func showState(w io.Writer, v service.DecisionView) {
	if names := append(foldFlagNames(v.Card), viewFlagNames(v.Flags)...); len(names) > 0 {
		fmt.Fprintf(w, "Flags:     %s\n", flagWords(names))
	}
	for _, a := range v.Answers {
		status := orDefault(a.Status, "valid")
		fmt.Fprintf(w, "Answer %s: %s by %s (%s, %s, declared) [%s]\n", shortEvent(a.ID), format.SafeLine(a.Option), format.SafeLine(a.Author),
			format.SafeLine(a.Decider.Kind), format.SafeLine(a.Channel), status)
	}
	if o := outcomeOf(v); o != nil {
		fmt.Fprintf(w, "Outcome:   %s for answer %s by %s\n", format.SafeLine(o.Result), shortEvent(o.Answer), format.SafeLine(o.Author))
		if o.Refusal != nil {
			fmt.Fprintf(w, "Refusal:   %s\n", format.SafeLine(o.Refusal.Text))
		}
	}
	if wd := withdrawOf(v); wd != nil {
		fmt.Fprintf(w, "Withdrawn: %s %s by %s\n", format.SafeLine(wd.ReasonCode), format.SafeLine(wd.Reason), format.SafeLine(wd.Author))
	}
}

// shortEvent renders an event id for display. It is the full id: answer ids
// share a long time prefix, and 'outcome --answer' needs a distinguishing one.
func shortEvent(id string) string { return format.SafeLine(id) }
