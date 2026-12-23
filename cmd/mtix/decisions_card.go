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
	// backgroundOnRequest: the prompt that follows the card prints the full
	// background on m, so the card names only its length.
	backgroundOnRequest bool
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
// width. The short text comes first, the full background under its own header.
func showText(w io.Writer, v service.DecisionView, now time.Time, st textStyle) {
	renderDecisionCard(w, v, now, st, false)
}

func renderDecisionCard(w io.Writer, v service.DecisionView, now time.Time, st textStyle, interactive bool) {
	renderCardForViewer(cardWriter{w: w, st: st, interactive: interactive}, v, now, "")
}

func renderCardForViewer(c cardWriter, v service.DecisionView, now time.Time, viewer string) {
	req := v.Request
	if req == nil {
		req = &model.DecisionRequest{}
	}
	c.line(c.st.bold("DECISION " + format.SafeLine(v.ShortID)))
	c.line("")
	cardHeader(c, v, req, now)
	c.section("QUESTION")
	c.stored(req.Question)
	cardContext(c, v)
	if v.Request != nil { // nil: the request cannot be read, so nothing is known about its options
		cardOptions(c, req)
	}
	cardLinks(c, req.Links)
	cardState(c, v)
	if at := v.PossiblePlainReplyAt; at != nil {
		c.text("", "possible plain reply from the addressee at "+at.UTC().Format(time.RFC3339))
	}
	if req.Recommend != nil {
		c.section("RECOMMENDATION")
		if c.interactive {
			c.quotedAnswer("Option:", req.Recommend.Option)
			c.quotedAnswer("Reason:", req.Recommend.Reason)
		} else {
			c.text(cardIndent, recommendationText(req))
		}
	}
	if !c.interactive {
		cardEnding(c, v, viewer)
	}
}

// stored prints text of the asker, quoted, so that none of its lines can look
// like a card label or a prompt.
func (c cardWriter) stored(text string) {
	c.quotedAnswer("", text)
}

// cardContext prints the short text and the full background (MTIX-219.71). A
// missing part is named, never left out in silence.
func cardContext(c cardWriter, v service.DecisionView) {
	c.section("CONTEXT")
	if v.Request == nil {
		c.text(cardIndent, "The background cannot be read here ("+format.SafeLine(orDefault(v.Card.InvalidReason, "request unavailable"))+").")
		return
	}
	short, full := model.SplitDecisionContext(v.Request.Context)
	switch {
	case short != "":
		c.part(short)
	case full != "":
		c.text(cardIndent, "The asker gave no short summary.")
	default:
		c.text(cardIndent, "The asker gave no background.")
		return
	}
	if full != "" && c.backgroundOnRequest {
		c.line("")
		size := "1 line"
		if n := strings.Count(format.SafeBlock(full), "\n") + 1; n > 1 {
			size = fmt.Sprintf("%d lines", n)
		}
		c.text(cardIndent, "Background: "+size+". Type m to read it.")
		return
	}
	cardBackground(c, full)
}

func cardBackground(c cardWriter, full string) {
	c.section("BACKGROUND")
	if full == "" {
		c.text(cardIndent, "The asker gave no further background.")
		return
	}
	c.part(full)
}

// part prints one part of the context, or says that nothing of it is visible.
func (c cardWriter) part(text string) {
	if format.SafeBlock(text) == "" {
		c.text(cardIndent, "This part has no visible text.")
		return
	}
	c.stored(text)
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
	if strings.ContainsAny(label, "\r\n") || textColumns(cardIndent+name) > c.st.width {
		c.line(c.st.bold(fmt.Sprintf("%s%d.", cardIndent, number)))
		c.quotedAnswer("", label)
		return
	}
	// It fits: print it as it is. Wrapping again would reserve the deeper indent
	// and put the end of the label on a line without a mark.
	c.line(c.st.bold(strings.TrimRight(cardIndent+name, " ")))
}

func cardOptionBody(c cardWriter, o model.DecisionOption) {
	// Never wrapped: the id is copied into the answer command.
	c.line(optionIndent + c.st.dim("id: "+format.SafeLine(o.ID)))
	if o.Consequence != "" {
		c.quotedAnswer("If chosen:", o.Consequence)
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
		c.item(fmt.Sprintf("%s by %s (%s, %s, declared) [%s]  answer id %s", format.SafeLine(answerWord(a)),
			format.SafeLine(a.Author), format.SafeLine(a.Decider.Kind), format.SafeLine(a.Channel), orDefault(a.Status, "valid"), shortEvent(a.ID)))
		c.quotedAnswer("Note:", a.Note)
		c.quotedAnswer("Input value:", a.InputValue)
	}
	if o := outcomeOf(v); o != nil {
		c.section("OUTCOME")
		c.text(cardIndent, fmt.Sprintf("%s for answer %s by %s", format.SafeLine(o.Result), shortEvent(o.Answer), format.SafeLine(o.Author)))
		if o.Refusal != nil {
			c.quotedAnswer("Refusal:", o.Refusal.Text)
		}
	}
	if wd := withdrawOf(v); wd != nil {
		c.section("WITHDRAWN")
		c.text(cardIndent, fmt.Sprintf("%s by %s", format.SafeLine(wd.ReasonCode), format.SafeLine(wd.Author)))
		c.quotedAnswer("", wd.Reason)
	}
	if v.ClosedBy != nil {
		c.section("CLOSED BY")
		c.text(cardIndent, closedByText(v))
	}
}

// closedByText names the declared author of the closing events. An applied
// card says what that author did and points to the pinned answer, so nobody
// reads the person who recorded the outcome as the person who answered.
func closedByText(v service.DecisionView) string {
	by := v.ClosedBy
	if by.Author == nil {
		text := "unknown"
		if len(by.EventIDs) > 0 {
			ids := make([]string, len(by.EventIDs))
			for i, id := range by.EventIDs {
				ids[i] = format.EventID(id)
			}
			text += "; closing events: " + strings.Join(ids, ", ")
		}
		return text
	}
	who := format.SafeLine(*by.Author) + " (declared), who "
	switch v.Card.State {
	case service.DecisionApplied:
		return who + "recorded the outcome; for the answer, see the one marked pinned"
	case service.DecisionWithdrawn:
		return who + "withdrew the decision"
	case service.DecisionSuperseded:
		return who + "replaced it with a newer request"
	default:
		return who + "deleted the ticket"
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

func cardEnding(c cardWriter, v service.DecisionView, viewer string) {
	c.line("")
	if v.Card.State != service.DecisionOpen {
		c.line("This decision is " + stateWord(v.Card.State) + ".")
		return
	}
	c.answerHint(v.ShortID, viewer)
}

// answerHint prints the command that answers a card. It stays on one line when
// that fits. A narrower terminal gets the command on its own lines, continued
// with a backslash so that it can still be copied and run.
func (c cardWriter) answerHint(shortID, viewer string) {
	const label = "Answer at a terminal:"
	command := "mtix decisions show " + format.SafeLine(shortID)
	as, id := "", ""
	if viewer != "" {
		id = shellID(viewer)
		as = " --as " + id
	}
	if textColumns(label+" "+command+as) <= c.st.width {
		c.line(label + " " + command + as)
		return
	}
	c.line(label)
	if textColumns("  "+command+as) <= c.st.width {
		c.line("  " + command + as)
		return
	}
	if as == "" {
		c.line("  " + command)
		return
	}
	c.line("  " + command + " \\")
	if textColumns("   "+as) <= c.st.width {
		c.line("   " + as)
		return
	}
	// A long id stands alone: a single word cannot be folded any further.
	c.line("    --as \\")
	c.line("      " + id)
}

// shellID is an identity for a printed command, quoted when it needs it.
func shellID(raw string) string {
	id := format.SafeLine(raw)
	if strings.Trim(id, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-") != "" {
		return shellQuote(id)
	}
	return id
}

// Keep each line of stored text visibly separate from trusted field labels.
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
