// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// The human card of mtix decisions show (MTIX-219.38, ADR-008 section 2.4): a
// compact header block, then blank-line separated sections that each start
// with a header line. Every stored string goes through format.SafeLine or
// format.SafeBlock first. The --json card does not use any of this.

const (
	cardIndent   = "  "
	optionIndent = cardIndent + "   "
	cardKeyWidth = 10
)

// cardWriter prints the lines of one card.
type cardWriter struct {
	w           io.Writer
	st          textStyle
	interactive bool
}

func (c cardWriter) line(s string) { fmt.Fprintln(c.w, s) }

// section starts a section: a blank line, then the highlighted header.
func (c cardWriter) section(name string) {
	c.line("")
	c.line(c.st.header(name))
}

// text prints body wrapped, every line indented.
func (c cardWriter) text(indent, body string) {
	for _, l := range c.st.wrap(indent, indent, body) {
		c.line(l)
	}
}

// item prints body as one "- " entry; wrapped lines align with its text.
func (c cardWriter) item(body string) {
	for _, l := range c.st.wrap(cardIndent+"- ", cardIndent+"  ", body) {
		c.line(l)
	}
}

func (c cardWriter) key(name string) string {
	return cardIndent + c.st.dim(fmt.Sprintf("%-*s", cardKeyWidth, name))
}

// field prints "  Key       value" with the value wrapped under itself.
func (c cardWriter) field(name, value string) {
	for _, l := range c.st.wrap(c.key(name), cardIndent+strings.Repeat(" ", cardKeyWidth), value) {
		c.line(l)
	}
}

// showText prints one card for a person deciding (ADR-008 section 2.4). It is
// never cut: the whole context and every option are printed, wrapped to the
// width. Keeping a card short is the raising agent's job (about 40 lines is
// one screen).
func showText(w io.Writer, v service.DecisionView, now time.Time, st textStyle) {
	renderDecisionCard(w, v, now, st, false)
}

func renderDecisionCard(w io.Writer, v service.DecisionView, now time.Time, st textStyle, interactive bool) {
	req := v.Request
	if req == nil {
		req = &model.DecisionRequest{}
	}
	c := cardWriter{w: w, st: st, interactive: interactive}
	c.line(st.bold("DECISION " + format.SafeLine(v.ShortID)))
	c.line("")
	cardHeader(c, v, req, now)
	c.section("QUESTION")
	if interactive {
		c.quotedAnswer("", req.Question)
	} else {
		c.text(cardIndent, format.SafeBlock(req.Question))
	}
	if req.Context != "" {
		c.section("CONTEXT")
		if interactive {
			c.quotedAnswer("", req.Context)
		} else {
			c.text(cardIndent, format.SafeBlock(req.Context))
		}
	}
	if v.Request != nil { // nil: the request cannot be read, so nothing is known about its options
		cardOptions(c, req)
	}
	cardLinks(c, req.Links)
	cardState(c, v)
	if req.Recommend != nil {
		c.section("RECOMMENDATION")
		if interactive {
			c.quotedAnswer("Option:", req.Recommend.Option)
			c.quotedAnswer("Reason:", req.Recommend.Reason)
		} else {
			c.text(cardIndent, recommendationText(req))
		}
	}
	if !interactive {
		cardEnding(c, v)
	}
}

// cardHeader prints status, who asked and when, who must answer, the ticket
// and the deadline.
func cardHeader(c cardWriter, v service.DecisionView, req *model.DecisionRequest, now time.Time) {
	c.line(c.key("Status") + cardStatus(c.st, v, now))
	c.field("Asked by", fmt.Sprintf("%s (%s, declared)", format.SafeLine(v.Asker), format.SafeLine(orDefault(req.Asker.Kind, "agent"))))
	if v.RaisedAt != nil {
		c.field("Asked", fmt.Sprintf("%s (%s ago)", v.RaisedAt.UTC().Format(time.RFC3339), ageText(v.RaisedAt, now)))
	}
	c.field("Answer by", fmt.Sprintf("%s (%s)", format.SafeLine(v.To), answerWho(req)))
	c.field("Ticket", ticketText(v))
	if req.Deadline == "" {
		return
	}
	value := format.SafeLine(req.Deadline)
	if d, ok := deadlineOf(v); ok {
		left := "passed"
		switch {
		case !openState(v.Card.State):
			left = "closed"
		case !now.After(d):
			left = "in " + spanText(d.Sub(now))
		}
		value += " (" + left + ")"
	}
	c.field("Deadline", value)
}

func cardStatus(st textStyle, v service.DecisionView, now time.Time) string {
	word := stateWord(v.Card.State)
	switch {
	case overdue(v, now):
		return st.warn(word) + "  " + st.bad("OVERDUE")
	case openState(v.Card.State):
		return st.warn(word)
	}
	return st.good(word)
}

// cardOptions prints each option as its own numbered block.
func cardOptions(c cardWriter, req *model.DecisionRequest) {
	if len(req.Options) == 0 {
		c.section("OPTIONS")
		c.text(cardIndent, "None. Answer in your own words.")
		return
	}
	c.section(fmt.Sprintf("OPTIONS (%d)", len(req.Options)))
	for i, o := range req.Options {
		c.line("")
		c.optionLabel(i+1, orDefault(o.Label, o.ID))
		if req.Recommend != nil && req.Recommend.Option == o.ID {
			c.line(optionIndent + c.st.good("** RECOMMENDED **"))
		}
		cardOptionBody(c, o)
	}
}

func (c cardWriter) optionLabel(number int, label string) {
	name := fmt.Sprintf("%d. %s", number, format.SafeLine(label))
	if c.interactive && (strings.ContainsAny(label, "\r\n") || textColumns(cardIndent+name) > c.st.width) {
		c.line(c.st.bold(fmt.Sprintf("%s%d.", cardIndent, number)))
		c.quotedAnswer("", label)
		return
	}
	for _, line := range c.st.wrap(cardIndent, optionIndent, name) {
		c.line(c.st.bold(line))
	}
}

func cardOptionBody(c cardWriter, o model.DecisionOption) {
	// Never wrapped: the id is copied into the answer command.
	c.line(optionIndent + c.st.dim("id: "+format.SafeLine(o.ID)))
	if o.Consequence != "" {
		if c.interactive {
			c.quotedAnswer("If chosen:", o.Consequence)
		} else {
			c.text(optionIndent, "If chosen: "+format.SafeBlock(o.Consequence))
		}
	}
	if o.Input != nil {
		need := "optional"
		if o.Input.Required {
			need = "required"
		}
		hint := fmt.Sprintf("Takes an input value (%s, %s)", format.SafeLine(o.Input.Type), need)
		if !c.interactive {
			hint += ": add --input-value"
		}
		c.text(optionIndent, hint)
	}
	if o.NoteRequired {
		if c.interactive {
			c.text(optionIndent, "Needs a note")
		} else {
			c.text(optionIndent, "Needs a note: add --note")
		}
	}
}

func cardLinks(c cardWriter, links []model.DecisionLink) {
	if len(links) == 0 {
		return
	}
	c.section("LINKS")
	for i, l := range links {
		tag := ""
		if l.Required {
			tag += " (required)"
		}
		if l.OpenBeforeAnswer {
			if c.interactive {
				tag += fmt.Sprintf(" (link %d, open before answering)", i)
			} else {
				tag += fmt.Sprintf(" (open before answering, then add --opened-link %d)", i)
			}
		}
		c.item(format.SafeLine(l.Kind) + tag + ": " + format.SafeLine(l.URL))
	}
}

// cardState prints flags, answers, the outcome and a withdrawal, when present.
func cardState(c cardWriter, v service.DecisionView) {
	if names := append(foldFlagNames(v.Card), viewFlagNames(v.Flags)...); len(names) > 0 {
		c.section("FLAGS")
		c.text(cardIndent, flagWords(names))
	}
	if len(v.Answers) > 0 {
		c.section("ANSWERS")
	}
	for _, a := range v.Answers {
		c.item(fmt.Sprintf("%s by %s (%s, %s, declared) [%s]  answer id %s", format.SafeLine(orDefault(a.Option, "free text")),
			format.SafeLine(a.Author), format.SafeLine(a.Decider.Kind), format.SafeLine(a.Channel), orDefault(a.Status, "valid"), shortEvent(a.ID)))
		c.quotedAnswer("Note:", a.Note)
		c.quotedAnswer("Input value:", a.InputValue)
	}
	if o := outcomeOf(v); o != nil {
		c.section("OUTCOME")
		c.text(cardIndent, fmt.Sprintf("%s for answer %s by %s", format.SafeLine(o.Result), shortEvent(o.Answer), format.SafeLine(o.Author)))
		if o.Refusal != nil {
			c.text(cardIndent, "Refusal: "+format.SafeLine(o.Refusal.Text))
		}
	}
	if wd := withdrawOf(v); wd != nil {
		c.section("WITHDRAWN")
		c.text(cardIndent, fmt.Sprintf("%s %s by %s", format.SafeLine(wd.ReasonCode), format.SafeLine(wd.Reason), format.SafeLine(wd.Author)))
	}
}

// recommendationText names the recommended option by number and label, then
// gives the reason.
func recommendationText(req *model.DecisionRequest) string {
	r := req.Recommend
	text := format.SafeLine(r.Option)
	for i, o := range req.Options {
		if o.ID == r.Option {
			text = fmt.Sprintf("Option %d, %s", i+1, format.SafeLine(orDefault(o.Label, o.ID)))
		}
	}
	if r.Reason != "" {
		text += ". " + format.SafeLine(r.Reason)
	}
	return text
}

func cardEnding(c cardWriter, v service.DecisionView) {
	c.line("")
	if v.Card.State != service.DecisionOpen {
		c.line("This decision is " + stateWord(v.Card.State) + ".")
		return
	}
	c.line("Answer at a terminal: mtix decisions show " + format.SafeLine(v.ShortID))
}

// Keep each line of an answer visibly separate from trusted field labels.
// Even a long unbroken value must wrap here rather than at the terminal edge.
func (c cardWriter) quotedAnswer(label, raw string) {
	body := format.SafeBlock(raw)
	if body == "" {
		return
	}
	if label != "" {
		c.line(optionIndent + label)
	}
	const prefix = optionIndent + "> "
	room := c.st.width - len(prefix)
	for _, line := range strings.Split(body, "\n") {
		for _, part := range wrapLine(line, room) {
			start, columns := 0, 0
			for i, r := range part {
				if columns+runeColumns(r) > room && i > start {
					c.line(prefix + part[start:i])
					start, columns = i, 0
				}
				columns += runeColumns(r)
			}
			c.line(strings.TrimRight(prefix+part[start:], " "))
		}
	}
}
