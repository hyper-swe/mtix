// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hyper-swe/mtix/internal/hooks"
)

// knownFireEvents is the canonical FR-19.2 event set `hooks fire` accepts. It is
// the single source of truth for both the membership check and the "want one of"
// error text below, so the two never drift. (The domain package validates the
// same set internally when loading hooks.yaml, but keeps its predicate
// unexported; this mirrors it for the CLI's --event flag.)
var knownFireEvents = append([]string{
	hooks.EventCommentAddressed,
	hooks.EventStatusChanged,
	hooks.EventNodeCreated,
}, hooks.DecisionEvents()...)

// newHooksCmd creates the `mtix hooks` command group per FR-19.7 (MTIX-47.8),
// the config-facing observability subset: inspect the declared hooks and test a
// hooks.yaml against a sample event. It is read-only (plus --dry-run), so it is
// deliberately absent from isMutationCommand. The runtime `hooks log` view needs
// the dispatcher and lands separately.
func newHooksCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "hooks",
		Short: "Inspect and test FR-19 event hooks (.mtix/hooks.yaml)",
	}
	cmd.AddCommand(newHooksStatusCmd(), newHooksListCmd(), newHooksFireCmd(), newHooksTrustCmd(), newHooksStrictCmd(), newHooksAllowOriginCmd(), newHooksLogCmd(), newHooksExecDispatchCmd())
	return cmd
}

// newHooksLogCmd creates `mtix hooks log` (FR-19.7): the audit trail of hook
// firings — event id, hook, adapter, and outcome (delivered / error /
// skipped-untrusted) — newest first.
func newHooksLogCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "log",
		Short: "Show recent hook firings (audit trail, newest first)",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return runHooksLog(limit)
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 50, "Max entries to show")
	return cmd
}

func runHooksLog(limit int) error {
	if app.store == nil {
		return fmt.Errorf("not in an mtix project")
	}
	entries, err := app.store.ReadHookLog(context.Background(), limit)
	if err != nil {
		return err
	}
	out := NewOutputWriter(app.jsonOutput)
	if app.jsonOutput {
		return out.WriteJSON(entries)
	}
	if len(entries) == 0 {
		out.WriteHuman("(no hook firings recorded)\n")
		return nil
	}
	for _, e := range entries {
		detail := ""
		if e.Detail != "" {
			detail = "  (" + e.Detail + ")"
		}
		out.WriteHuman("%s  %s  %s  %s → %s  [%s]%s\n",
			e.FiredAt, e.Hook, e.NodeID, e.Event, e.Adapter, e.Outcome, detail)
	}
	return nil
}

// newHooksTrustCmd creates per-hook operator approval commands (FR-19).
func newHooksTrustCmd() *cobra.Command {
	var status, program bool
	cmd := &cobra.Command{
		Use: "trust [hook]", Short: "Review or inspect exec hook approvals on this host",
		Long: "Review one configured exec hook and save its host-specific approval outside the project. Requires terminal stdin outside an agent session. Editing that hook or its project scripts requires another review. With --program, instead approve the hook's program for strict program mode (see mtix hooks strict); the approval is bound to the symlink-resolved program path, the hook and the project. Use --status without a hook name to list all trusted exec hooks, or with a name to inspect one. Use hooks status --json for corrective guidance.",
		Args: func(cmd *cobra.Command, args []string) error {
			if status && !program {
				return cobra.MaximumNArgs(1)(cmd, args)
			}
			return cobra.ExactArgs(1)(cmd, args)
		},
		RunE: func(_ *cobra.Command, args []string) error {
			if app.mtixDir == "" {
				return fmt.Errorf("not in an mtix project")
			}
			approvals, err := hooks.ProcessApprovals(app.mtixDir)
			if err != nil {
				return err
			}
			if status && len(args) == 0 {
				return runHooksTrustStatus(approvals)
			}
			if program {
				return runHooksTrustProgram(approvals, args[0], status, hookStdinTerminal())
			}
			return runHooksTrustInput(approvals, args[0], status, hookStdinTerminal())
		},
	}
	cmd.Flags().BoolVar(&status, "status", false, "Show one hook's approval, or list all trusted hooks if no name is given")
	cmd.Flags().BoolVar(&program, "program", false, "Approve the hook's program for strict program mode")
	return cmd
}

func runHooksTrustInput(approvals *hooks.Approvals, name string, status, terminal bool) error {
	cfg, warnings := hooks.Load(app.mtixDir)
	printHookWarnings(warnings)
	var selected *hooks.Hook
	for i := range cfg.Hooks {
		if cfg.Hooks[i].Name == name && slices.Contains(cfg.Hooks[i].Deliver, hooks.AdapterExec) {
			selected = &cfg.Hooks[i]
			break
		}
	}
	if selected == nil {
		return fmt.Errorf("configured exec hook %q not found", name)
	}
	out := NewOutputWriter(app.jsonOutput)
	if !status {
		if _, err := fmt.Fprintf(os.Stderr, "exec hook %q: %v (events: %s)\n", name, selected.Exec.Command, strings.Join(selected.Match.Events, ", ")); err != nil {
			return fmt.Errorf("show hook: %w", err)
		}
		review, err := approvals.ApproveSelected(*selected, terminal)
		if err != nil {
			return err
		}
		if review.Needed {
			if _, err := fmt.Fprintf(os.Stderr, "Program review: %s\nFix: %s\n", review.Detail, review.Fix); err != nil {
				return fmt.Errorf("show program review: %w", err)
			}
		}
	}
	decisions, err := approvals.Check()
	if err != nil {
		return err
	}
	decision := decisions[name]
	if app.jsonOutput {
		return out.WriteJSON(decision)
	}
	out.WriteHuman("%s: trusted=%t\nFix: %s\n", name, decision.Trusted, decision.Fix)
	return nil
}

// newHooksListCmd creates `mtix hooks list`, which loads .mtix/hooks.yaml and
// prints each hook with its subscribed events and delivery adapters. Honors the
// global --json flag.
func newHooksListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List configured hooks with their events and delivery adapters",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return runHooksList()
		},
	}
}

// runHooksList loads and lists the configured hooks. hooks.Load never fails; any
// validation warnings for dropped hooks are surfaced on stderr so the operator
// can see which hook was disabled and why.
func runHooksList() error {
	if app.mtixDir == "" {
		return fmt.Errorf("not in an mtix project")
	}

	cfg, warnings := hooks.Load(app.mtixDir)
	printHookWarnings(warnings)

	out := NewOutputWriter(app.jsonOutput)

	if app.jsonOutput {
		type hookOut struct {
			Name    string   `json:"name"`
			Events  []string `json:"events"`
			Deliver []string `json:"deliver"`
		}
		list := make([]hookOut, 0, len(cfg.Hooks))
		for _, h := range cfg.Hooks {
			list = append(list, hookOut{Name: h.Name, Events: h.Match.Events, Deliver: h.Deliver})
		}
		return out.WriteJSON(list)
	}

	if len(cfg.Hooks) == 0 {
		out.WriteHuman("(no hooks configured)\n")
		return nil
	}
	for _, h := range cfg.Hooks {
		out.WriteHuman("%s\n", h.Name)
		out.WriteHuman("  events:  %s\n", strings.Join(h.Match.Events, ", "))
		out.WriteHuman("  deliver: %s\n", strings.Join(h.Deliver, ", "))
	}
	return nil
}

// newHooksFireCmd creates `mtix hooks fire`, which builds a sample event from the
// flags and reports which configured hooks would match it and which adapters each
// would deliver to. Requires --dry-run: real delivery needs the dispatcher, which
// is built separately, so any non-dry-run invocation is a no-op with a note.
func newHooksFireCmd() *cobra.Command {
	var (
		event     string
		node      string
		toAgent   string
		fromAgent string
		statusTo  string
		synced    bool
		dryRun    bool
	)
	cmd := &cobra.Command{
		Use:   "fire",
		Short: "Test hooks.yaml against a sample event (dry-run only, for now)",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return runHooksFire(event, node, toAgent, fromAgent, statusTo, synced, dryRun)
		},
	}
	cmd.Flags().StringVar(&event, "event", "",
		"event name (required): "+strings.Join(knownFireEvents, ", "))
	cmd.Flags().StringVar(&node, "node", "", "affected node id (drives the `under` subtree filter)")
	cmd.Flags().StringVar(&toAgent, "to", "", "addressee agent (drives the to-agent filter)")
	cmd.Flags().StringVar(&fromAgent, "from", "", "origin/author agent (drives the from-agent-not filter)")
	cmd.Flags().StringVar(&statusTo, "status-to", "", "new status (drives the status-to filter)")
	cmd.Flags().BoolVar(&synced, "synced", false, "treat the event as arriving via hub replication")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false,
		"preview matches without delivering (currently the only supported mode)")
	_ = cmd.MarkFlagRequired("event")
	return cmd
}

// runHooksFire matches a sample event (built from the flags) against the
// configured hooks and reports the matches. Delivery is not performed: only
// --dry-run is supported until the dispatcher lands.
func runHooksFire(event, node, toAgent, fromAgent, statusTo string, synced, dryRun bool) error {
	if app.mtixDir == "" {
		return fmt.Errorf("not in an mtix project")
	}
	if !slices.Contains(knownFireEvents, event) {
		return fmt.Errorf("unknown event %q (want one of: %s)", event, strings.Join(knownFireEvents, ", "))
	}
	if !dryRun {
		fmt.Fprintln(os.Stderr,
			"hooks fire: only --dry-run is supported until the dispatcher lands; no hooks were delivered")
		return nil
	}

	cfg, warnings := hooks.Load(app.mtixDir)
	printHookWarnings(warnings)

	evt := hooks.Event{
		Name:     event,
		NodeID:   node,
		Author:   fromAgent,
		ToAgent:  toAgent,
		StatusTo: statusTo,
		Synced:   synced,
	}
	matched := cfg.MatchingHooks(evt)

	out := NewOutputWriter(app.jsonOutput)

	if app.jsonOutput {
		type matchOut struct {
			Name    string   `json:"name"`
			Deliver []string `json:"deliver"`
		}
		list := make([]matchOut, 0, len(matched))
		for _, h := range matched {
			list = append(list, matchOut{Name: h.Name, Deliver: h.Deliver})
		}
		return out.WriteJSON(map[string]any{"event": event, "matched": list})
	}

	if len(matched) == 0 {
		out.WriteHuman("(no hooks match this event)\n")
		return nil
	}
	out.WriteHuman("%d hook(s) match %s:\n", len(matched), event)
	for _, h := range matched {
		out.WriteHuman("  %s -> %s\n", h.Name, strings.Join(h.Deliver, ", "))
	}
	return nil
}

// printHookWarnings surfaces hooks.Load validation warnings on stderr, one per
// line, so a dropped/disabled hook is visible without failing the command.
func printHookWarnings(warnings []string) {
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "warning: "+w)
	}
}
