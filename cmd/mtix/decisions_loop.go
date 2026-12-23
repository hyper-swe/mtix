// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

var errWalkQuit = errors.New("end of decision review")

type decisionLoop struct {
	r   *decisionRun
	ctx context.Context
	in  *bufio.Reader
}

func (r *decisionRun) canWalk() bool {
	human, _ := r.env.human()
	return !r.json && human && r.env.promptTTY != nil && r.env.promptTTY(r.out()) && r.env.promptTTY(r.cmd.ErrOrStderr())
}

// A future mtix user name belongs here. The display fallback never grants
// permission to answer or substitutes for the author on the journal event.
func decisionDisplayName(id string) string {
	if id == "" || id == "cli" {
		return "user"
	}
	return id
}

func walkSkip(v service.DecisionView, who string) string {
	switch {
	case v.Request == nil:
		return "request unavailable"
	case who == "" || who == "cli":
		return "choose an identity with --as"
	case who == v.Asker:
		return "you asked this question"
	case who != v.To && !slices.Contains(v.Request.Answerers, who):
		return "not an answerer"
	case answerableBy(v.Request) != "user" && answerableBy(v.Request) != "any":
		return "not open to a person"
	}
	return ""
}

func (r *decisionRun) walk(views []service.DecisionView) error {
	ctx, stop := signal.NotifyContext(r.cmd.Context(), os.Interrupt)
	defer stop()
	loop := decisionLoop{r: r, ctx: ctx, in: bufio.NewReader(r.cmd.InOrStdin())}
	answered, skipped := 0, 0
	for _, v := range views {
		if ctx.Err() != nil {
			break
		}
		if v.Card.State != service.DecisionOpen {
			continue
		}
		err := loop.card(v)
		if errors.Is(err, errWalkQuit) {
			break
		}
		if err == nil {
			answered++
			continue
		}
		skipped++
		msg := "Skipped " + format.SafeLine(v.ShortID)
		if !errors.Is(err, errDecisionDeclined) {
			msg += ": " + format.SafeLine(err.Error())
		}
		fmt.Fprintln(r.out(), msg)
	}
	_, err := fmt.Fprintf(r.out(), "answered %d, skipped %d\n", answered, skipped)
	return err
}

func (l *decisionLoop) card(v service.DecisionView) error {
	var card bytes.Buffer
	renderDecisionCard(&card, v, l.r.env.now(), l.r.env.style(), true)
	if _, err := card.WriteTo(l.r.out()); err != nil {
		return errWalkQuit
	}
	if reason := walkSkip(v, l.r.who); reason != "" {
		return errors.New(reason)
	}
	opts, err := l.options(v.Request)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(mutationContext())
	defer cancel()
	stop := context.AfterFunc(l.ctx, cancel)
	defer stop()
	return l.r.answerPreview(ctx, v, opts, l)
}

// Use one buffered reader across cards, values and confirmations. A final
// partial line (including a lone y at EOF) is never consent.
func (l *decisionLoop) ask(prompt string) (string, error) {
	if l.ctx.Err() != nil {
		return "", errWalkQuit
	}
	if n, err := io.WriteString(l.r.cmd.ErrOrStderr(), prompt); err != nil || n != len(prompt) {
		return "", errWalkQuit
	}
	line := strings.TrimSpace(l.readLine())
	if l.ctx.Err() != nil || line == "q" {
		return "", errWalkQuit
	}
	if line == "" || line == "s" {
		return "", errDecisionDeclined
	}
	return line, nil
}

func (l *decisionLoop) readLine() string {
	read := func() string {
		line, err := l.in.ReadString('\n')
		if err != nil {
			return "q"
		}
		return line
	}
	if l.r.cmd.InOrStdin() != os.Stdin {
		return read()
	}
	// A terminal read may still be blocked when the command is interrupted.
	done := make(chan string, 1)
	go func() { done <- read() }()
	select {
	case line := <-done:
		return line
	case <-l.ctx.Done():
		return "q"
	}
}

func (l *decisionLoop) options(req *model.DecisionRequest) (decisionAnswerOpts, error) {
	var o decisionAnswerOpts
	var err error
	if len(req.Options) == 0 {
		o.note, err = l.ask("Answer (s skip, q quit): ")
	} else {
		var choice model.DecisionOption
		choice, err = l.choose(req.Options)
		if err == nil {
			err = l.fields(&o, choice)
		}
	}
	if err != nil {
		return o, err
	}
	for i, link := range req.Links {
		if !link.OpenBeforeAnswer {
			continue
		}
		reply, e := l.ask(fmt.Sprintf("Have you opened link %d (%s)? [y/N] ", i, format.SafeLine(link.URL)))
		if e != nil {
			return o, e
		}
		if !decisionYes(reply) {
			return o, errDecisionDeclined
		}
		o.opened = append(o.opened, i)
	}
	return o, nil
}

func (l *decisionLoop) choose(options []model.DecisionOption) (model.DecisionOption, error) {
	prompt := "Option number or id (id:NAME for a literal id, s skip, q quit): "
	for {
		line, err := l.ask(prompt)
		if err != nil {
			return model.DecisionOption{}, err
		}
		for i, o := range options {
			if line == "id:"+o.ID || line == strconv.Itoa(i+1) {
				return o, nil
			}
		}
		for _, o := range options {
			if line == o.ID {
				return o, nil
			}
		}
		prompt = "Unknown option. Enter a number or id (id:NAME for a literal id, s skip, q quit): "
	}
}

func (l *decisionLoop) fields(o *decisionAnswerOpts, choice model.DecisionOption) error {
	o.option = choice.ID
	if input := choice.Input; input != nil {
		hint := "required"
		if !input.Required {
			hint = "optional, - to omit"
		}
		value, err := l.ask(fmt.Sprintf("Input (%s, %s): ", format.SafeLine(input.Type), hint))
		if err != nil {
			return err
		}
		if input.Required || value != "-" {
			o.input = value
		}
	}
	if choice.NoteRequired {
		note, err := l.ask("Required note: ")
		if err != nil {
			return err
		}
		o.note = note
	}
	return nil
}

func (l *decisionLoop) confirm(v service.DecisionView, a model.DecisionAnswer) error {
	var buf bytes.Buffer
	c := cardWriter{w: &buf, st: l.r.env.style()}
	c.line("Review " + format.SafeLine(v.ShortID) + " from " + format.SafeLine(v.Asker))
	c.quotedAnswer("Question:", v.Request.Question)
	for _, o := range v.Request.Options {
		if o.ID == a.Option {
			c.quotedAnswer("Option "+format.SafeLine(o.ID)+":", orDefault(o.Label, o.ID))
			c.quotedAnswer("If chosen:", o.Consequence)
			break
		}
	}
	c.quotedAnswer("Input value:", a.InputValue)
	c.quotedAnswer("Note:", a.Note)
	if len(a.OpenedLinks) > 0 {
		fmt.Fprintf(&buf, "Opened links: %v\n", a.OpenedLinks)
	}
	fmt.Fprintf(&buf, "Send answer as %s (user, cli-tty, declared)? [y/N] ", format.SafeLine(decisionDisplayName(l.r.who)))
	line, err := l.ask(buf.String())
	if err != nil {
		return err
	}
	if !decisionYes(line) {
		return errDecisionDeclined
	}
	return nil
}
