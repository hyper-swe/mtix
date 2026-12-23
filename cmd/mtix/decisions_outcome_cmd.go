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

// receiptOpts are the --receipt-* flags shared by outcome and withdraw.
type receiptOpts struct {
	ledger, run, hash, kind, at string
	seq                         float64
	seqSet                      bool
}

func registerReceiptFlags(cmd *cobra.Command, o *receiptOpts) {
	f := cmd.Flags()
	f.StringVar(&o.ledger, "receipt-ledger", "", "Receipt: ledger name")
	f.StringVar(&o.run, "receipt-run", "", "Receipt: run id")
	f.Float64Var(&o.seq, "receipt-seq", 0, "Receipt: sequence number")
	f.StringVar(&o.hash, "receipt-hash", "", "Receipt: hash")
	f.StringVar(&o.kind, "receipt-kind", "", "Receipt: kind")
	f.StringVar(&o.at, "receipt-at", "", "Receipt: time (RFC 3339)")
}

// receipt returns the receipt the flags describe, or nil when none was given.
func (o *receiptOpts) receipt(cmd *cobra.Command) *model.DecisionReceipt {
	o.seqSet = cmd.Flags().Changed("receipt-seq")
	if o.ledger == "" && o.run == "" && o.hash == "" && o.kind == "" && o.at == "" && !o.seqSet {
		return nil
	}
	var seq *float64
	if o.seqSet {
		value := o.seq
		seq = &value
	}
	return &model.DecisionReceipt{Ledger: o.ledger, Run: o.run, Seq: seq, Hash: o.hash, Kind: o.kind, At: o.at}
}

// decisionOutcomeOpts are the flags of mtix decisions outcome.
type decisionOutcomeOpts struct {
	applied, refused                  bool
	answer, resolve, text, code, rkey string
	seen                              []string
	receipt                           receiptOpts
}

func newDecisionsOutcomeCmd() *cobra.Command {
	var o decisionOutcomeOpts
	cmd := &cobra.Command{
		Use:   "outcome <id> (--applied | --refused --text <why>) [flags]",
		Short: "Report what the asker did with an answer (asker only)",
		Long: `Report the outcome of an answer. Only the asker may write one.

  --applied                 you acted on the answer
  --refused --text <why>    you could not act on it; --code <id> is an
                            optional machine code. The text is kept verbatim.
  --answer <id>             the answer this is about (a unique prefix of its
                            event id, as listed by 'show'); default: the
                            pinned answer, or the only answer
  --resolve-conflict <id>   when answers conflict, apply the chosen one; the
                            choice is recorded as the outcome's answer
  --seen <id>               an answer you saw before refusing (repeat;
                            default: the refused answer)
  --receipt-ledger/-run/-seq/-hash/-kind/-at   optional proof of what you did
  --request-key <k>         your retry key (default: a fresh one)

Applying the same answer again is idempotent.`,
		Args: cobra.ExactArgs(1),
		RunE: withAutoExport(func(cmd *cobra.Command, args []string) error {
			r, err := newDecisionRun(cmd)
			if err != nil {
				return err
			}
			return r.outcome(mutationContext(), cmd, args[0], o)
		}),
	}
	f := cmd.Flags()
	f.BoolVar(&o.applied, "applied", false, "You acted on the answer")
	f.BoolVar(&o.refused, "refused", false, "You could not act on the answer")
	f.StringVar(&o.answer, "answer", "", "The answer this outcome is about (event id or unique prefix)")
	f.StringVar(&o.resolve, "resolve-conflict", "", "Apply this answer when answers conflict")
	f.StringVar(&o.text, "text", "", "With --refused: why (kept verbatim)")
	f.StringVar(&o.code, "code", "", "With --refused: a machine code")
	f.StringArrayVar(&o.seen, "seen", nil, "With --refused: an answer you saw (repeat)")
	f.StringVar(&o.rkey, "request-key", "", "Your retry key (default: a fresh one)")
	registerReceiptFlags(cmd, &o.receipt)
	return cmd
}

func (r *decisionRun) outcome(ctx context.Context, cmd *cobra.Command, ref string, o decisionOutcomeOpts) error {
	if o.applied == o.refused {
		return invalidFlag("give exactly one of --applied or --refused")
	}
	view, err := r.svc.PreviewWrite(ctx, ref)
	if err != nil {
		return err
	}
	req := service.OutcomeRequest{Ref: view.ID, Author: r.who, RequestKey: keyOrNew(o.rkey), Result: "applied"}
	if req.Answer, err = pickAnswer(view, firstNonEmpty(o.resolve, o.answer)); err != nil {
		return err
	}
	if o.resolve != "" && o.answer != "" && o.resolve != o.answer {
		return invalidFlag("--resolve-conflict and --answer name different answers")
	}
	req.ResolveConflict = map[bool]string{true: req.Answer}[o.resolve != ""]
	if o.applied {
		req.Receipt = o.receipt.receipt(cmd)
	} else {
		req.Result, req.Refusal = "refused", &model.DecisionRefusal{Text: o.text, Code: o.code}
		if req.SeenAnswers, err = pickAnswers(view, o.seen); err != nil {
			return err
		}
	}
	res, err := r.svc.Outcome(ctx, req)
	if err != nil {
		return err
	}
	return r.emit(resultJSON(res), func(w io.Writer) { outcomeText(w, res, req.Result, view.ShortID) })
}

func outcomeText(w io.Writer, res service.DecisionResult, result, short string) {
	if res.Idempotent {
		fmt.Fprintf(w, "Already recorded (idempotent). State: %s.\n", stateWord(res.State))
		return
	}
	fmt.Fprintf(w, "Recorded outcome %s for %s. State: %s.\n", result, short, stateWord(res.State))
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// pickAnswer resolves an answer id from a unique prefix; with no prefix it
// takes the pinned answer, else the only answer.
func pickAnswer(v service.DecisionView, prefix string) (string, error) {
	if prefix == "" {
		switch {
		case v.Card.PinnedAnswerID != "":
			return v.Card.PinnedAnswerID, nil
		case v.Card.EffectiveAnswer != "":
			return v.Card.EffectiveAnswer, nil
		case len(v.Answers) == 1:
			return v.Answers[0].ID, nil
		}
		return "", decisionRefused(service.DecisionInvalidInput, "name one with --answer (ids: mtix decisions show "+v.ShortID+")",
			"%s has %d answers and none is pinned", v.ShortID, len(v.Answers))
	}
	var hits []string
	for _, a := range v.Answers {
		if a.ID == prefix {
			return a.ID, nil
		}
		if strings.HasPrefix(a.ID, prefix) {
			hits = append(hits, a.ID)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return "", decisionRefused(service.DecisionInvalidInput, "list them: mtix decisions show "+v.ShortID, "no answer matches %q", format.SafeLine(prefix))
	}
	return "", decisionRefused(service.DecisionAmbiguousID, "use a longer prefix", "answer prefix %q matches %d answers", format.SafeLine(prefix), len(hits))
}

func pickAnswers(v service.DecisionView, prefixes []string) ([]string, error) {
	var out []string
	for _, p := range prefixes {
		id, err := pickAnswer(v, p)
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

// decisionWithdrawOpts are the flags of mtix decisions withdraw.
type decisionWithdrawOpts struct {
	reasonCode, reason, rkey        string
	elsewhere                       bool
	elsewhereChannel, elsewhereKind string
	receipt                         receiptOpts
}

func newDecisionsWithdrawCmd() *cobra.Command {
	var o decisionWithdrawOpts
	cmd := &cobra.Command{
		Use:   "withdraw <id> --reason-code <code> [--reason <text>]",
		Short: "Withdraw a decision you raised (asker only)",
		Long: `Withdraw a decision you raised. Only the asker may withdraw; repeating a
withdraw is idempotent.

  --reason-code <code>      why, as a short code (for example no_longer_needed)
  --reason <text>           why, in words
  --answered-elsewhere      you got the answer outside mtix: also give
                            --elsewhere-channel <name> and
                            --elsewhere-decider user|agent (a --receipt-* proof
                            is optional); allowed while the card is open or
                            conflicted
  --request-key <k>         your retry key (default: a fresh one)`,
		Args: cobra.ExactArgs(1),
		RunE: withAutoExport(func(cmd *cobra.Command, args []string) error {
			r, err := newDecisionRun(cmd)
			if err != nil {
				return err
			}
			return r.withdraw(mutationContext(), cmd, args[0], o)
		}),
	}
	f := cmd.Flags()
	f.StringVar(&o.reasonCode, "reason-code", "", "Why, as a short code")
	f.StringVar(&o.reason, "reason", "", "Why, in words")
	f.BoolVar(&o.elsewhere, "answered-elsewhere", false, "You got the answer outside mtix")
	f.StringVar(&o.elsewhereChannel, "elsewhere-channel", "", "With --answered-elsewhere: where the answer came from")
	f.StringVar(&o.elsewhereKind, "elsewhere-decider", "", "With --answered-elsewhere: user or agent")
	f.StringVar(&o.rkey, "request-key", "", "Your retry key (default: a fresh one)")
	registerReceiptFlags(cmd, &o.receipt)
	_ = cmd.MarkFlagRequired("reason-code")
	return cmd
}

func (r *decisionRun) withdraw(ctx context.Context, cmd *cobra.Command, ref string, o decisionWithdrawOpts) error {
	view, err := r.svc.PreviewWrite(ctx, ref)
	if err != nil {
		return err
	}
	w := model.DecisionWithdraw{ReasonCode: o.reasonCode, Reason: o.reason}
	if o.elsewhere {
		if o.elsewhereChannel == "" || o.elsewhereKind == "" {
			return invalidFlag("--answered-elsewhere needs --elsewhere-channel and --elsewhere-decider")
		}
		el := &model.DecisionElsewhere{Channel: o.elsewhereChannel, Decider: model.DecisionActor{Kind: o.elsewhereKind}}
		if rc := o.receipt.receipt(cmd); rc != nil {
			el.Receipt = *rc
		}
		w.Elsewhere = el
	}
	res, err := r.svc.Withdraw(ctx, service.WithdrawRequest{Ref: view.ID, Author: r.who, RequestKey: keyOrNew(o.rkey), Withdraw: w})
	if err != nil {
		return err
	}
	return r.emit(resultJSON(res), func(out io.Writer) {
		if res.Idempotent {
			fmt.Fprintf(out, "Already withdrawn (idempotent). State: %s.\n", stateWord(res.State))
			return
		}
		fmt.Fprintf(out, "Withdrew %s. State: %s.\n", view.ShortID, stateWord(res.State))
	})
}
