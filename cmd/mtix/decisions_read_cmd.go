// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// decisionListOpts are the flags of mtix decisions list.
type decisionListOpts struct {
	legacy                             bool
	all, closedUnacked, count, history bool
	to, state, key, category           string
	since                              string
}

func newDecisionsListCmd() *cobra.Command { return decisionListing(false) }

func decisionListing(history bool) *cobra.Command {
	o := decisionListOpts{history: history}
	stateHelp := "Only this state (open, answered, conflicted, applied, withdrawn, superseded, invalid)"
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List open decisions addressed to you",
		Long: `List decisions. By default: open, answered and conflicted decisions addressed to
you, with overdue and conflicted ones first, then the oldest.

  --legacy           show only read-only legacy requests and reply commands
  --all              every addressee, not only you
  --to <id>          decisions addressed to <id>
  --state <state>    only this state (open, answered, conflicted, applied,
                     withdrawn, superseded, invalid); closed states are
                     hidden unless named. Use lowercase; unknown states fail.
  --key <key>        only the cards raised with this key
  --category <name>  only this category
  --since <when>     raised since a duration ago (24h) or an RFC 3339 time
  --closed-unacked   decisions that closed without your answer and that you
                     have not acknowledged (mtix decisions ack-closed <id>)
  --count            print only the number of matching decisions

Set-aside decisions are hidden and counted in the footer.
At a personal terminal, review open cards in order and confirm each answer.
Use s to skip or q to quit. Pipes, agent sessions, --count and --json do not prompt.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := validateDecisionListState(cmd, history); err != nil {
				return err
			}
			r, err := newDecisionRun(cmd)
			if err != nil {
				return err
			}
			return r.list(context.Background(), o)
		},
	}
	if history {
		cmd.Use = "history"
		cmd.Short = "List decision history"
		cmd.Long = `List answered, applied, withdrawn, superseded and invalid decisions addressed
to you, including answers awaiting an outcome. Open and conflicted cards are
not history. Newest request first, then event id ascending for ties; unknown
request times come last. Use --all for every addressee or --to for one.
Use show <id> --json for the full card and timeline.`
		stateHelp = "Only this state (answered, applied, withdrawn, superseded, invalid)"
	}
	registerDecisionListFlags(cmd, &o, stateHelp)
	return cmd
}

func validateDecisionListState(cmd *cobra.Command, history bool) error {
	if !cmd.Flags().Changed("state") {
		return nil
	}
	states := service.DecisionStates()
	if history {
		states = historyStates()
	}
	state, err := cmd.Flags().GetString("state")
	if err != nil {
		return err
	}
	if !slices.Contains(states, service.DecisionState(state)) {
		return fmt.Errorf("--state must be one of %v: %w", states, model.ErrInvalidInput)
	}
	return nil
}

func registerDecisionListFlags(cmd *cobra.Command, o *decisionListOpts, stateHelp string) {
	f := cmd.Flags()
	if !o.history {
		f.BoolVar(&o.legacy, "legacy", false, "List read-only legacy requests with a reply command")
	}
	f.BoolVar(&o.all, "all", false, "Every addressee, not only you")
	f.StringVar(&o.to, "to", "", "Only decisions addressed to this id")
	f.StringVar(&o.state, "state", "", stateHelp)
	f.StringVar(&o.key, "key", "", "Only cards raised with this key")
	f.StringVar(&o.category, "category", "", "Only this category")
	f.StringVar(&o.since, "since", "", "Raised since a duration ago (24h) or an RFC 3339 time")
	f.BoolVar(&o.closedUnacked, "closed-unacked", false, "Closed without your answer and not yet acknowledged")
	f.BoolVar(&o.count, "count", false, "Print only the number of matching decisions")
}

// parseSince reads --since as a duration back from now or an RFC 3339 time.
func parseSince(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return now.Add(-d), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("--since %q is neither a duration (24h) nor an RFC 3339 time: %w", s, model.ErrInvalidInput)
	}
	return t, nil
}

// fetchDecisions collects every page of one filter.
func (r *decisionRun) fetchDecisions(ctx context.Context, f service.DecisionFilter) ([]service.DecisionView, error) {
	var all []service.DecisionView
	err := r.eachDecisionPage(ctx, f, func(views []service.DecisionView) { all = append(all, views...) })
	if err != nil {
		return nil, err
	}
	return all, nil
}

// eachDecisionPage follows every page of one filter and hands each to visit.
func (r *decisionRun) eachDecisionPage(ctx context.Context, f service.DecisionFilter, visit func([]service.DecisionView)) error {
	f.Limit = r.pageSize
	for {
		page, err := r.svc.List(ctx, r.viewer(), f)
		if err != nil {
			return fmt.Errorf("list decisions: %w", err)
		}
		visit(page.Views)
		if page.Next == "" {
			return nil
		}
		f.Cursor = page.Next
	}
}

func (r *decisionRun) list(ctx context.Context, o decisionListOpts) error {
	since, err := parseSince(o.since, r.env.now())
	if err != nil {
		return err
	}
	f := service.DecisionFilter{Category: o.category, State: o.state, Since: since, Addressee: o.to}
	if o.defaultAddressee() {
		f.Addressee = r.viewer()
	}
	if o.legacy {
		return r.listLegacy(ctx, o, f)
	}
	views, err := r.fetchDecisions(ctx, f)
	if err != nil {
		return err
	}
	shown, foot := selectDecisions(views, o, r.env.now())
	foot.For = f.Addressee
	if o.count {
		return r.emit(map[string]int{"count": len(shown)}, func(w io.Writer) { fmt.Fprintln(w, len(shown)) })
	}
	if o.defaultAddressee() && !o.history {
		if foot.ClosedUnacked, err = r.countClosedUnacked(ctx, f, o.key); err != nil {
			return err
		}
	}
	if !o.history && r.canWalk() {
		listText(r.out(), shown, r.env.now(), foot)
		return r.walk(shown)
	}
	cards := make([]decisionCardJSON, 0, len(shown))
	for _, v := range shown {
		cards = append(cards, cardJSON(v))
	}
	now := r.env.now()
	doc := decisionListJSON{Schema: "mtix.decision-list/1", Items: cards, NextCursor: "", Now: now, Viewer: r.viewerJSON(),
		Legacy: []legacyEntry{}, Count: len(cards), Open: foot.Open, ClosedUnacked: foot.ClosedUnacked, SetAside: foot.SetAside}
	if o.history {
		return r.emit(doc, func(w io.Writer) { historyText(w, shown) })
	}
	return r.emit(doc, func(w io.Writer) { listText(w, shown, r.env.now(), foot) })
}

// countClosedUnacked counts the closures the viewer has not acknowledged,
// whoever they are addressed to: a listed answerer is told of them too. The
// other filters of f and the key still apply. It reads page by page and keeps
// no card (MTIX-219.69).
func (r *decisionRun) countClosedUnacked(ctx context.Context, f service.DecisionFilter, key string) (int, error) {
	f.Addressee = ""
	count := 0
	err := r.eachDecisionPage(ctx, f, func(views []service.DecisionView) {
		for i := range views {
			v := views[i]
			if matchesDecisionKey(v, key) && v.Flags != nil && v.Flags.ClosedWithoutYourAnswer {
				count++
			}
		}
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

// decisionViewerJSON identifies the viewer whose flags appear on the cards.
type decisionViewerJSON struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Channel string `json:"channel"`
}

// viewerJSON describes the acting identity and the channel it would answer on.
func (r *decisionRun) viewerJSON() decisionViewerJSON {
	if human, _ := r.env.human(); human {
		return decisionViewerJSON{ID: r.viewer(), Kind: "user", Channel: "cli-tty"}
	}
	return decisionViewerJSON{ID: r.viewer(), Kind: "agent", Channel: "cli"}
}

// decisionListJSON adds counts to the list envelope. The command reads
// local decision cards only, so legacy is empty and synced_at is null.
type decisionListJSON struct {
	Schema        string             `json:"schema"`
	Items         []decisionCardJSON `json:"items"`
	NextCursor    string             `json:"next_cursor"`
	Now           time.Time          `json:"now"`
	SyncedAt      *time.Time         `json:"synced_at"`
	Viewer        decisionViewerJSON `json:"viewer"`
	Legacy        []legacyEntry      `json:"legacy"`
	Count         int                `json:"count"`
	Open          int                `json:"open"`
	ClosedUnacked int                `json:"closed_unacked"`
	SetAside      int                `json:"set_aside"`
}

// selectDecisions applies the client-side filters, counts the footer from the
// whole fetched set and orders what is shown: conflicted first, then overdue,
// then oldest first (unknown age last).
func selectDecisions(views []service.DecisionView, o decisionListOpts, now time.Time) ([]service.DecisionView, listFooter) {
	var foot listFooter
	var shown []service.DecisionView
	for i := range views {
		v := views[i]
		if o.history && !slices.Contains(historyStates(), v.Card.State) {
			continue
		}
		if !matchesDecisionKey(v, o.key) {
			continue
		}
		if !o.history && !o.closedUnacked && v.Flags != nil && v.Flags.NeedsAttention {
			foot.Attention = append(foot.Attention, v.ShortID)
		}
		aside := v.Flags != nil && v.Flags.SetAside
		unacked := v.Flags != nil && v.Flags.ClosedWithoutYourAnswer
		foot.countDecision(v, o, aside, unacked)

		if keepDecision(v, o, aside, unacked) {
			shown = append(shown, v)
		}
	}
	if o.history {
		return shown, foot // List already orders by request time descending, then id ascending.
	}
	slices.SortStableFunc(shown, func(a, b service.DecisionView) int { return compareDecisions(a, b, now) })
	return shown, foot
}

func (o decisionListOpts) defaultAddressee() bool {
	return o.to == "" && !o.all && !o.closedUnacked
}

func (f *listFooter) countDecision(v service.DecisionView, o decisionListOpts, aside, unacked bool) {
	switch {
	case unacked:
		f.ClosedUnacked++
	case aside:
		f.SetAside++
	case !o.history && openState(v.Card.State):
		f.Open++
	}
}

// matchesDecisionKey applies --key; an empty key matches every card.
func matchesDecisionKey(v service.DecisionView, key string) bool {
	return key == "" || (v.Request != nil && v.Request.Key == key)
}

func keepDecision(v service.DecisionView, o decisionListOpts, aside, unacked bool) bool {
	switch {
	case o.closedUnacked:
		return unacked
	case o.history || o.state != "":
		return true // the service already filtered the state
	}
	return openState(v.Card.State) && !aside
}

func decisionRank(v service.DecisionView, now time.Time) int {
	switch {
	case v.Card.State == service.DecisionConflicted:
		return 0
	case overdue(v, now):
		return 1
	}
	return 2
}

func compareDecisions(a, b service.DecisionView, now time.Time) int {
	if ra, rb := decisionRank(a, now), decisionRank(b, now); ra != rb {
		return ra - rb
	}
	switch {
	case a.RaisedAt == nil && b.RaisedAt == nil:
		return 0
	case a.RaisedAt == nil:
		return 1
	case b.RaisedAt == nil:
		return -1
	}
	return a.RaisedAt.Compare(*b.RaisedAt)
}

func newDecisionsShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <id>",
		Short: "Show one decision",
		Long: `Show one decision: question, who asked and who may answer, options, links,
answers, outcome and presentation flags. <id> is a short id (d-7f3a91c2), a
unique prefix of it, or the full event id; an ambiguous prefix lists the
candidates. --json prints the mtix.decision/1 card with the full timeline.
Both formats show the first applied outcome for the pinned answer, or the
latest valid outcome from the asker if no answer is pinned.
CONTEXT is the asker's short text and BACKGROUND the rest; a missing part is
named. When you are asked for an answer, type m at the first prompt to read the
background. Each answer includes its note and input value when present.
If a web answer was saved but the card was unavailable, check it here before
retrying. Use the same answer and request key for a retry.
With a verified loopback server for this board, the card starts with its
local address. Otherwise it explains how to start mtix serve. JSON adds
url or url_hint. The address contains no session token.

Without --json the card prints in full, wrapped to the terminal (40 to 120
columns; 80 when output is not a terminal). Nothing is cut, so a card over about
40 lines scrolls off one screen. At a personal terminal, choose and confirm
an answer to this open card or press Return to skip. Pipes and agent sessions
do not prompt.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r, err := newDecisionRun(cmd)
			if err != nil {
				return err
			}
			v, err := r.svc.Show(context.Background(), args[0], r.viewer())
			if err != nil {
				return err
			}
			show := decisionShowResource(cmd.Context(), v)
			if !r.json {
				if writeErr := show.writeAddress(r.out()); writeErr != nil {
					return writeErr
				}
			}
			if v.Card.State == service.DecisionOpen && r.canWalk() {
				return r.walk([]service.DecisionView{v})
			}
			return r.emit(show, func(w io.Writer) {
				if f := cmd.Flag("as"); f != nil && f.Changed {
					renderCardForViewer(cardWriter{w: w, st: r.env.style()}, v, r.env.now(), f.Value.String())
					return
				}
				showText(w, v, r.env.now(), r.env.style())
			})
		},
	}
}
