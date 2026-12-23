// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// errDecisionDeclined reports an answer that was not confirmed.
var errDecisionDeclined = errors.New("answer not sent: confirmation declined")

// decisionAnswerOpts are the flags of mtix decisions answer.
type decisionAnswerOpts struct {
	option, input, note, requestKey string
	yes, own                        bool
	opened                          []int
}

func newDecisionsAnswerCmd() *cobra.Command {
	var o decisionAnswerOpts
	cmd := &cobra.Command{
		Use:   "answer <id>",
		Short: "Answer a decision",
		Long: `Answer a decision as the addressee (or a listed answerer; never the asker).

<id> must be the full short id (d-7f3a91c2) or the full event id: a prefix is
not accepted here. At a terminal with no agent-harness session marker you are
asked to confirm on a terminal (stdin, stdout and stderr). Check the question,
asker, option, input value, note and opened links, then enter y or yes and press
Return. If the request changed, look again before answering.
That is a person's answer (channel cli-tty) and records declared evidence: the
ancestor process names, the terminal session id and the markers that were
unset. Anywhere else (a pipe, an agent session) the answer is refused, because
no flag turns a non-terminal answer into a person's answer.

--yes sends the answer without a prompt as an AGENT answer (channel cli). It
works only when the decision is answerable_by any.

Repeating the same answer is idempotent; a different answer after yours is
refused (CONFLICT) while answered. Reusing a request key returns the earlier
result, not a new answer, even if the supplied values differ.

  --option <id>        the option you choose
  --input-value <v>    the value for an option that takes input
  --own                answer in your own words (--note) instead of a listed
                       option; it approves none of them
  --note <text>        your note (required by some options and free-text asks)
  --opened-link <n>    declare that you opened link n (0-based, as listed by
                       'show'), for links marked open before answering
  --request-key <k>    your own retry key (default: a fresh one)`,
		Args: cobra.ExactArgs(1),
		RunE: withAutoExport(func(cmd *cobra.Command, args []string) error {
			r, err := newDecisionRun(cmd)
			if err != nil {
				return err
			}
			return r.answer(mutationContext(), args[0], o)
		}),
	}
	f := cmd.Flags()
	f.StringVar(&o.option, "option", "", "The option you choose")
	f.BoolVar(&o.own, "own", false, "Answer in your own words (--note) instead of a listed option")
	f.StringVar(&o.input, "input-value", "", "The value for an option that takes input")
	f.StringVar(&o.note, "note", "", "Your note")
	f.IntSliceVar(&o.opened, "opened-link", nil, "Declare that you opened link <n> (0-based)")
	f.StringVar(&o.requestKey, "request-key", "", "Your retry key (default: a fresh one)")
	f.BoolVar(&o.yes, "yes", false, "Send as an agent answer without a prompt (answerable_by any only)")
	return cmd
}

func (r *decisionRun) answer(ctx context.Context, ref string, o decisionAnswerOpts) error {
	if !fullShortID(ref) {
		return decisionRefused(service.DecisionInvalidInput, "use the full short id, for example d-7f3a91c2 (see: mtix decisions list)",
			"answer needs the full short id (d- and 8 hex characters) or the full event id, not %q", format.SafeLine(ref))
	}
	view, err := r.svc.PreviewWrite(ctx, ref)
	if err != nil {
		return err
	}
	if ref != view.ID && ref != view.ShortID {
		return decisionRefused(service.DecisionInvalidInput, "use the full short id or full event id", "answer does not accept a prefix")
	}
	return r.answerPreview(ctx, view, o, nil)
}

func (r *decisionRun) answerPreview(ctx context.Context, view service.DecisionView, o decisionAnswerOpts, walk *decisionLoop) error {
	ans := model.DecisionAnswer{Option: o.option, InputValue: o.input, Note: o.note, OpenedLinks: o.opened}
	if derr := r.declareAnswerer(view, o.yes, &ans); derr != nil {
		return derr
	}
	if err := r.checkNewAnswer(ctx, view, o, ans); err != nil {
		return err
	}
	if walk != nil {
		if err := walk.confirm(view, ans); err != nil {
			return err
		}
		return withAutoExport(func(_ *cobra.Command, _ []string) error {
			if walk.ctx.Err() != nil {
				return errWalkQuit
			}
			return r.saveAnswer(ctx, view, o, ans, true)
		})(r.cmd, nil)
	}
	if !o.yes {
		if cerr := r.confirm(view, ans); cerr != nil {
			return cerr
		}
	}
	return r.saveAnswer(ctx, view, o, ans, false)
}

// checkNewAnswer refuses a new answer before a person is asked to confirm it.
// A key that already wrote this card's answer is a retry: it goes on to the
// service, which returns the earlier result (MTIX-219.76).
func (r *decisionRun) checkNewAnswer(ctx context.Context, view service.DecisionView, o decisionAnswerOpts, ans model.DecisionAnswer) error {
	if o.requestKey != "" {
		retry, err := r.svc.IsAnswerRetry(ctx, view.ID, r.who, o.requestKey)
		if err != nil || retry {
			return err
		}
	}
	return service.CheckOwnAnswer(view, o.own, ans)
}

func (r *decisionRun) saveAnswer(ctx context.Context, view service.DecisionView, o decisionAnswerOpts, ans model.DecisionAnswer, onlyOpen bool) error {
	res, err := r.svc.Answer(ctx, service.AnswerRequest{OnlyOpen: onlyOpen, Confirmed: &view, Ref: view.ID, Author: r.who, RequestKey: keyOrNew(o.requestKey), Answer: ans, OwnAnswer: o.own})
	if err != nil {
		return err
	}
	return r.emit(resultJSON(res), func(w io.Writer) { answerText(w, res, view) })
}

func keyOrNew(k string) string {
	if k != "" {
		return k
	}
	return uuid.NewString()
}

// declareAnswerer fills decider, channel and evidence, or refuses (ADR-008
// section 5.2). It never reads a flag that could upgrade a non-terminal answer.
func (r *decisionRun) declareAnswerer(view service.DecisionView, yes bool, a *model.DecisionAnswer) error {
	human, markers := r.env.human()
	switch {
	case yes:
		if view.Request == nil || view.Request.AnswerableBy != "any" {
			return decisionRefused(service.DecisionUserChannel, "a person must answer this decision at a terminal",
				"--yes sends an agent answer and works only when the decision is answerable_by any")
		}
		a.Decider, a.Channel = model.DecisionActor{Kind: "agent"}, "cli"
	case human:
		a.Decider, a.Channel, a.Evidence = model.DecisionActor{Kind: "user"}, "cli-tty", r.env.evidence()
	default:
		why := "stdin or stdout is not a terminal"
		if len(markers) > 0 {
			why = "an agent-session marker is set (" + strings.Join(markers, ", ") + ")"
		}
		return decisionRefused(service.DecisionUserChannel, "answer in your own terminal; an agent may use --yes only when answerable_by is any",
			"a person's answer needs a terminal with no agent-session marker: %s", why)
	}
	return nil
}

// confirm asks the [y/N] question of ADR-008 section 2.4. The prompt repeats
// the short id, the question and the asker so a grinding or forged id cannot
// be confirmed blind.
func (r *decisionRun) confirm(view service.DecisionView, a model.DecisionAnswer) error {
	q := ""
	if view.Request != nil {
		q = view.Request.Question
	}
	out := r.cmd.ErrOrStderr()
	if r.env.promptTTY == nil || !r.env.promptTTY(out) {
		return decisionRefused(service.DecisionUserChannel, "use a terminal for stderr", "confirmation needs a terminal")
	}
	prompt := fmt.Sprintf("%s %q from %s\n%sSend answer as %s (%s, %s, declared)? [y/N] ",
		format.SafeLine(view.ShortID), format.SafeLine(q), format.SafeLine(view.Asker), answerFields(a, listsOptions(view)),
		format.SafeLine(r.who), format.SafeLine(a.Decider.Kind), format.SafeLine(a.Channel))
	if n, err := io.WriteString(out, prompt); err != nil || n != len(prompt) {
		return fmt.Errorf("%w: could not display the full prompt", errDecisionDeclined)
	}
	line, err := bufio.NewReader(r.cmd.InOrStdin()).ReadString('\n')
	if err != nil {
		return errDecisionDeclined
	}
	if !decisionYes(line) {
		return errDecisionDeclined
	}
	return nil
}

func decisionYes(line string) bool {
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes"
}

// listsOptions reports whether the card lists options, so an answer without
// one is an own answer and not the plain answer to a free-text card.
func listsOptions(v service.DecisionView) bool {
	return v.Request != nil && len(v.Request.Options) > 0
}

func answerFields(a model.DecisionAnswer, listed bool) string {
	option := "none (free text)"
	if listed {
		option = "none (own answer, none of the listed options)"
	}
	if a.Option != "" {
		option = format.SafeLine(strconv.Quote(a.Option))
	}
	return fmt.Sprintf("Option: %s\nInput value: %s\nNote: %s\nOpened links: %v\n",
		option, format.SafeLine(strconv.Quote(a.InputValue)), format.SafeLine(strconv.Quote(a.Note)), a.OpenedLinks)
}

func answerText(w io.Writer, res service.DecisionResult, view service.DecisionView) {
	if res.CardUnavailable {
		fmt.Fprintf(w, "Answer saved (event %s). Check mtix decisions show %s before retrying.\n",
			format.EventID(res.EventID), format.SafeLine(res.DecisionID))
		return
	}
	if repeat := res.Repeat; repeat != nil {
		if repeat.KeyReplay {
			fmt.Fprintln(w, "Request key already used; nothing new was written.")
		}
		fmt.Fprintf(w, "Stored answer %s:\n%s", format.SafeLine(repeat.Event.ID), answerFields(*repeat.Event.Payload.DecisionAnswer, listsOptions(view)))
		if repeat.Different {
			fmt.Fprintln(w, "Your submission differs. Use a new request key for a new answer; a different answer conflicts while the card is answered.")
		} else {
			fmt.Fprintf(w, "Already answered (idempotent). State: %s.\n", stateWord(res.State))
		}
		return
	}
	fmt.Fprintf(w, "Answered %s. The asker's inbox has it. State: %s%s.\n", view.ShortID, stateWord(res.State), awaitingNote(res.State, view))
}

func awaitingNote(s service.DecisionState, v service.DecisionView) string {
	if s == service.DecisionAnswered && v.Request != nil && v.Request.RequiresOutcome {
		return " (awaiting outcome)"
	}
	return ""
}
