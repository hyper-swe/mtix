// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// decisionRaiseOpts are the flags of mtix decisions raise.
type decisionRaiseOpts struct {
	to, question, contextText, contextFile  string
	options, inputs, links, linksRequired   []string
	linksOpenFirst, answerers, sources      []string
	recommend, reason, deadline, answerable string
	key, category, requestKey               string
	requiresOutcome                         bool
}

func newDecisionsRaiseCmd() *cobra.Command {
	var o decisionRaiseOpts
	cmd := &cobra.Command{
		Use:   "raise <ticket> --to <id> --question <text> [flags]",
		Short: "Raise a decision on a ticket",
		Long: `Raise a decision: ask <id> a question about a ticket and wait for the answer.

The request is a comment on the ticket, addressed to --to, so it lands in that
agent's or person's inbox. The answer arrives in YOUR inbox. mtix fills in the
ticket chain itself; you never supply it.

Start with a plain summary. Put a cost or risk that cannot be undone in the
summary or the option's consequence, and keep each option description to one
sentence. Give the full background: the situation, what was tried, the cost and
risk of each option, what happens without an answer, and where the evidence is.
Never include secrets, passwords, tokens, keys or private personal data. The text
goes to every replica; protocol 1 cannot erase it.

Little background for a person prints a warning, but the question is raised: read
the result before you raise it again.

  --option id="label|consequence"   an option (repeat). A trailing ! on the id
                                    (id!="...") makes a note required.
  --input id=type[:required]        the option takes input of this type
  --recommend id --reason "..."     your recommendation
  --link kind=url                   a link (repeat)
  --link-required kind=url          a link the answerer must have
  --link-open kind=url              a required link that must be opened before
                                    answering
  --context "..."                   the situation in one plain paragraph
  --context-file <file>             the full background: UTF-8 text in a regular
                                    file (no pipe). With --context the text comes
                                    first, then the file; 32768 bytes together
  --deadline <RFC 3339>             when you need the answer
  --answerable-by user|any          user (default): only a person at a
                                    terminal may answer; any: an agent may
  --answerer <id>                   another id allowed to answer (repeat)
  --key <key>                       reuse with changed content and a fresh
                                    request key to replace your current card;
                                    identical content keeps the same card
  --category <name>  --source k=v   labels (source repeats)
  --requires-outcome=false          do not expect an outcome report; the card
                                    then never reaches APPLIED (warns)
  --request-key <k>                 your retry key (default: a fresh one)

Example:
  mtix decisions raise MTIX-188 --to founder \
    --question "Drop the legacy relay format in 0.7.0?" \
    --context "Two boards still need the old format." --context-file background.md \
    --option drop="Remove the reader|Old relays stop syncing" \
    --option keep="Keep the reader|One more release of dual code" \
    --recommend keep --reason "two boards still use it"`,
		Args: cobra.ExactArgs(1),
		RunE: withAutoExport(func(cmd *cobra.Command, args []string) error { return runDecisionsRaise(cmd, args[0], o) }),
	}
	registerRaiseFlags(cmd, &o)
	return cmd
}

func runDecisionsRaise(cmd *cobra.Command, ticket string, o decisionRaiseOpts) error {
	r, err := newDecisionRun(cmd)
	if err != nil {
		return err
	}
	o.requiresOutcome, _ = cmd.Flags().GetBool("requires-outcome")
	if cmd.Flags().Changed("requires-outcome") && !o.requiresOutcome {
		fmt.Fprintln(cmd.ErrOrStderr(), "warning: --requires-outcome=false: nobody will be asked to report whether the answer was applied, so this card never reaches APPLIED")
	}
	return r.raise(mutationContext(), ticket, o)
}

func registerRaiseFlags(cmd *cobra.Command, o *decisionRaiseOpts) {
	f := cmd.Flags()
	f.StringVar(&o.to, "to", "", "Who must answer (an agent or person id)")
	f.StringVar(&o.question, "question", "", "The question")
	f.StringVar(&o.contextText, "context", "", "Background for the answerer")
	f.StringVar(&o.contextFile, "context-file", "", "Read the full background from a regular file (added after --context)")
	f.StringArrayVar(&o.options, "option", nil, `An option: id="label|consequence" (id! makes a note required)`)
	f.StringArrayVar(&o.inputs, "input", nil, "An option's input: id=type[:required]")
	f.StringVar(&o.recommend, "recommend", "", "The option you recommend")
	f.StringVar(&o.reason, "reason", "", "Why you recommend it")
	f.StringArrayVar(&o.links, "link", nil, "A link: kind=url")
	f.StringArrayVar(&o.linksRequired, "link-required", nil, "A required link: kind=url")
	f.StringArrayVar(&o.linksOpenFirst, "link-open", nil, "A link to open before answering: kind=url")
	f.StringVar(&o.deadline, "deadline", "", "When you need the answer (RFC 3339)")
	f.StringVar(&o.answerable, "answerable-by", "", "user (default) or any")
	f.StringArrayVar(&o.answerers, "answerer", nil, "Another id allowed to answer")
	f.StringVar(&o.key, "key", "", "Reuse this key with changed content and a fresh request key to replace your current card")
	f.StringVar(&o.category, "category", "", "A category label")
	f.StringArrayVar(&o.sources, "source", nil, "A source label: k=v")
	f.Bool("requires-outcome", true, "Expect an outcome report (false: the card never reaches APPLIED)")
	f.StringVar(&o.requestKey, "request-key", "", "Your retry key (default: a fresh one)")
	_ = cmd.MarkFlagRequired("to")
	_ = cmd.MarkFlagRequired("question")
}

func (r *decisionRun) raise(ctx context.Context, ticket string, o decisionRaiseOpts) error {
	req, err := o.request(r.asKind())
	if err != nil {
		return err
	}
	outcome := o.requiresOutcome
	res, err := r.svc.Raise(ctx, service.RaiseRequest{Author: r.who, TicketID: ticket, To: o.to,
		RequestKey: keyOrNew(o.requestKey), Request: req, RequiresOutcome: &outcome})
	if err != nil {
		return err
	}
	short := service.DecisionShortID(res.DecisionID)
	result := resultJSON(res)
	if res.Background != nil {
		warning := backgroundWarning(*res.Background, res.DecisionID, r.cmd.Flag("as").Value.String())
		result.Warnings = []string{warning}
		fmt.Fprintln(r.cmd.ErrOrStderr(), "warning: "+warning)
	}
	return r.emit(result, func(w io.Writer) {
		if res.Idempotent {
			fmt.Fprintf(w, "Already raised as %s on %s \u2192 %s (no change).\n", short, format.SafeLine(ticket), format.SafeLine(o.to))
			return
		}
		fmt.Fprintf(w, "Raised %s on %s \u2192 %s. The answer will arrive in your inbox.\n", short, format.SafeLine(ticket), format.SafeLine(o.to))
	})
}

// asKind is the declared kind of the asker: a person at a terminal, else an agent.
func (r *decisionRun) asKind() string {
	if human, _ := r.env.human(); human {
		return "user"
	}
	return "agent"
}

// request builds the wire request from the flags. mtix fills the ticket chain.
func (o decisionRaiseOpts) request(askerKind string) (model.DecisionRequest, error) {
	background, err := o.background()
	if err != nil {
		return model.DecisionRequest{}, err
	}
	req := model.DecisionRequest{Question: o.question, Context: background, Deadline: o.deadline,
		AnswerableBy: o.answerable, Answerers: o.answerers, Key: o.key, Category: o.category,
		Asker: model.DecisionActor{Kind: askerKind}}
	if req.Options, err = parseOptions(o.options, o.inputs); err != nil {
		return req, err
	}
	if req.Links, err = parseLinks(o.links, o.linksRequired, o.linksOpenFirst); err != nil {
		return req, err
	}
	if req.Source, err = parseSources(o.sources); err != nil {
		return req, err
	}
	if o.recommend != "" {
		req.Recommend = &model.DecisionRecommendation{Option: o.recommend, Reason: o.reason}
	}
	return req, nil
}

func invalidFlag(format string, args ...any) error {
	return decisionRefused(service.DecisionInvalidInput, "", format, args...)
}

// parseOptions reads id="label|consequence" (id! = note required) and then
// attaches id=type[:required] inputs.
func parseOptions(specs, inputs []string) ([]model.DecisionOption, error) {
	var opts []model.DecisionOption
	for _, s := range specs {
		id, rest, ok := strings.Cut(s, "=")
		if !ok || id == "" {
			return nil, invalidFlag("--option %q: want id=\"label|consequence\"", s)
		}
		note := strings.HasSuffix(id, "!")
		label, cons, _ := strings.Cut(rest, "|")
		opts = append(opts, model.DecisionOption{ID: strings.TrimSuffix(id, "!"), Label: label, Consequence: cons, NoteRequired: note})
	}
	for _, s := range inputs {
		id, spec, ok := strings.Cut(s, "=")
		typ, flag, _ := strings.Cut(spec, ":")
		if !ok || typ == "" || (flag != "" && flag != "required") {
			return nil, invalidFlag("--input %q: want id=type or id=type:required", s)
		}
		i := optionIndex(opts, id)
		if i < 0 {
			return nil, invalidFlag("--input %q names no --option", s)
		}
		opts[i].Input = &model.DecisionInput{Type: typ, Required: flag == "required"}
	}
	return opts, nil
}

func optionIndex(opts []model.DecisionOption, id string) int {
	for i := range opts {
		if opts[i].ID == id {
			return i
		}
	}
	return -1
}

func parseLinks(plain, required, openFirst []string) ([]model.DecisionLink, error) {
	var links []model.DecisionLink
	for _, group := range []struct {
		specs []string
		req   bool
		open  bool
	}{{plain, false, false}, {required, true, false}, {openFirst, true, true}} {
		for _, s := range group.specs {
			kind, url, ok := strings.Cut(s, "=")
			if !ok || kind == "" || url == "" {
				return nil, invalidFlag("link %q: want kind=url", s)
			}
			links = append(links, model.DecisionLink{Kind: kind, URL: url, Required: group.req, OpenBeforeAnswer: group.open})
		}
	}
	return links, nil
}

func parseSources(specs []string) (map[string]string, error) {
	if len(specs) == 0 {
		return nil, nil //nolint:nilnil // no source labels
	}
	out := map[string]string{}
	for _, s := range specs {
		k, v, ok := strings.Cut(s, "=")
		if !ok || k == "" {
			return nil, invalidFlag("--source %q: want k=v", s)
		}
		out[k] = v
	}
	return out, nil
}
