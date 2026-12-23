// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/service"
)

// newDecisionsCmd creates the mtix decisions group (ADR-008 section 2.4,
// MTIX-219.9). Every subcommand goes through service.DecisionService; the
// commands only parse flags, capture evidence and render.
func newDecisionsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "decisions",
		Short: "List, answer and raise decisions",
		Long: `The Decisions view: one place to see and answer every pending decision.

A decision is a question an agent asks a person (or another agent) and waits
on. It is a comment on a ticket, so it syncs like any other and lands in the
addressee's inbox. Ids look like d-7f3a91c2; reads accept a unique prefix of
the full id, but 'answer' needs the full short id (d- and 8 hex characters).

Who answers: only the addressee or a listed answerer, never the asker. A
person answers at a terminal with no agent-harness session marker, after a
[y/N] confirmation that repeats the question and the asker. --yes sends the
answer as an agent and works only when the decision is answerable_by any.

For browser answers, open uses decisions.answer_as, then author_id.
For other commands identity is --as <id>, else your author id (MTIX_AUTHOR_ID or
'mtix config set author_id <id>'). Use --json for the stable machine shape.`,
	}
	cmd.PersistentFlags().String("as", "", "Act as this identity (default: your author id)")
	cmd.AddCommand(
		newDecisionsListCmd(), decisionListing(true), newDecisionsShowCmd(), newDecisionsAnswerCmd(),
		newDecisionsRaiseCmd(), newDecisionsOutcomeCmd(), newDecisionsWithdrawCmd(),
		newDecisionsAckCmd("ack-closed", "closed", "Acknowledge one closed decision you did not answer"),
		newDecisionsAckCmd("ack-attention", "attention", "Acknowledge one decision that needs attention"),
		newDecisionsAckCmd("set-aside", "set_aside", "Set one decision aside (local, presentation only)"),
		newDecisionsReindexCmd(), newDecisionsOpenCmd(),
	)
	return cmd
}

// decisionRun is what one decisions subcommand needs.
type decisionRun struct {
	cmd  *cobra.Command
	svc  *service.DecisionService
	who  string // the acting identity: --as, else the author id
	env  decisionEnv
	json bool

	// pageSize is the list page size; zero takes the service default.
	pageSize int
}

func newDecisionRun(cmd *cobra.Command) (*decisionRun, error) {
	if app.store == nil {
		return nil, errors.New("not in an mtix project")
	}
	env := currentDecisionEnv()
	svc, err := service.NewDecisionService(service.NewSQLiteDecisionStore(app.store), service.DecisionConfig{RequiredLinkKind: app.configSvc.DecisionLinkKind, MaxRefusals: app.configSvc.DecisionMaxRefusals, AwaitingOutcomeDays: app.configSvc.DecisionAwaitingDays, Now: env.now})
	if err != nil {
		return nil, fmt.Errorf("decision service: %w", err)
	}
	who := app.authorID
	if f := cmd.Flag("as"); f != nil && f.Value.String() != "" {
		who = f.Value.String()
	}
	return &decisionRun{cmd: cmd, svc: svc, who: who, env: env, json: app.jsonOutput, pageSize: 200}, nil
}

// viewer is the identity whose presentation flags are shown; the placeholder
// "cli" author is nobody, so flags are omitted.
func (r *decisionRun) viewer() string {
	if r.who == "cli" {
		return ""
	}
	return r.who
}

func (r *decisionRun) out() io.Writer { return r.cmd.OutOrStdout() }

// emit prints v as indented JSON in --json mode, else runs text.
func (r *decisionRun) emit(v any, text func(w io.Writer)) error {
	if r.json {
		enc := json.NewEncoder(r.out())
		enc.SetIndent("", "  ")
		if err := enc.Encode(v); err != nil {
			return fmt.Errorf("write json: %w", err)
		}
		return nil
	}
	text(r.out())
	return nil
}

// decisionRefused builds a coded refusal for a rule only the command can see.
func decisionRefused(code service.DecisionCode, fix, format string, args ...any) error {
	return &service.DecisionError{Code: code, Msg: fmt.Sprintf(format, args...), Fix: fix}
}

// fullShortID reports whether ref is a full short id (d- and 8 hex characters)
// or a full event id: the only refs an answer accepts (ADR-008 section 2.1).
func fullShortID(ref string) bool {
	if hex, ok := strings.CutPrefix(ref, "d-"); ok {
		return len(hex) == 8 && isLowerHex(hex)
	}
	return len(ref) >= 26 && !strings.HasPrefix(ref, "d-")
}

func isLowerHex(s string) bool {
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// decisionResultJSON is the --json shape of every mutation.
type decisionResultJSON struct {
	Schema     string `json:"schema"`
	ID         string `json:"id"`
	ShortID    string `json:"short_id"`
	EventID    string `json:"event_id"`
	State      string `json:"state,omitempty"`
	Saved      bool   `json:"saved,omitempty"`
	Idempotent bool   `json:"idempotent"`
	// Warnings is absent when there are none.
	Warnings []string `json:"warnings,omitempty"`
}

func resultJSON(res service.DecisionResult) decisionResultJSON {
	return decisionResultJSON{Schema: "mtix.decision-result/1", ID: res.DecisionID, ShortID: service.DecisionShortID(res.DecisionID),
		Saved: res.CardUnavailable, EventID: res.EventID, State: string(res.State), Idempotent: res.Idempotent}
}
