// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/format"
)

// decisionAckJSON is the --json shape of a single-card acknowledgement.
type decisionAckJSON struct {
	Schema  string `json:"schema"`
	ID      string `json:"id"`
	ShortID string `json:"short_id"`
	Kind    string `json:"kind"`
	By      string `json:"by"`
}

// newDecisionsAckCmd builds ack-closed, ack-attention and set-aside: each
// records one local, presentation-only acknowledgement for the acting identity
// (ADR-008 section 5.5). They never change a decision's state or sync.
func newDecisionsAckCmd(use, kind, short string) *cobra.Command {
	var before string
	cmd := &cobra.Command{
		Use:   use + " <id>",
		Short: short,
		Long: short + `.

The acknowledgement is local to this machine and to the identity you act as
(--as, else your author id). It hides the card from your attention lists until
a new event arrives on it. It never changes the decision or reaches other
machines.`,
		Args: func(cmd *cobra.Command, args []string) error {
			if kind == "closed" && cmd.Flags().Changed("before") {
				return cobra.NoArgs(cmd, args)
			}
			return cobra.ExactArgs(1)(cmd, args)
		},
		RunE: withAutoExport(func(cmd *cobra.Command, args []string) error {
			r, err := newDecisionRun(cmd)
			if err != nil {
				return err
			}
			if kind == "closed" && cmd.Flags().Changed("before") {
				return r.bulkClosed(mutationContext(), before)
			}
			return r.ack(mutationContext(), args[0], kind)
		}),
	}
	if kind == "closed" {
		cmd.Use = use + " [<id> | --before <timestamp>]"
		cmd.Flags().StringVar(&before, "before", "", "Confirm closures first seen locally before this RFC 3339 timestamp at a terminal")
	}
	return cmd
}

func (r *decisionRun) ack(ctx context.Context, ref, kind string) error {
	view, err := r.svc.PreviewWrite(ctx, ref)
	if err != nil {
		return err
	}
	switch kind {
	case "closed":
		err = r.svc.AckClosed(ctx, view.ID, r.who)
	case "attention":
		err = r.svc.AckAttention(ctx, view.ID, r.who)
	default:
		err = r.svc.SetAside(ctx, view.ID, r.who)
	}
	if err != nil {
		return err
	}
	doc := decisionAckJSON{Schema: "mtix.decision-ack/1", ID: view.ID, ShortID: view.ShortID, Kind: kind, By: r.who}
	return r.emit(doc, func(w io.Writer) {
		fmt.Fprintf(w, "Recorded %s for %s as %s.\n", kind, view.ShortID, format.SafeLine(r.who))
	})
}

func newDecisionsReindexCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "reindex",
		Short: "Rebuild the local decision index from the journal",
		Long: `Rebuild the local decision index (decision_index and its helper tables) from
the synced journal. The index is derived data and never synced: rebuilding it
changes no decision. Use it after restoring a database, or when 'list' and
'show' disagree with what the journal holds. Local acknowledgements and the
record of what you answered on this machine are kept.`,
		Args: cobra.NoArgs,
		RunE: withAutoExport(func(cmd *cobra.Command, _ []string) error {
			r, err := newDecisionRun(cmd)
			if err != nil {
				return err
			}
			if rerr := r.svc.Reindex(mutationContext()); rerr != nil {
				return rerr
			}
			return r.emit(map[string]any{"schema": "mtix.decision-reindex/1", "reindexed": true},
				func(w io.Writer) { fmt.Fprintln(w, "Decision index rebuilt.") })
		}),
	}
}
