// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	mtixhttp "github.com/hyper-swe/mtix/internal/api/http"
	"github.com/hyper-swe/mtix/internal/service"
)

func newDecisionsOpenCmd() *cobra.Command {
	var port int
	var revoke bool
	cmd := &cobra.Command{
		Use: "open", Short: "Print a one-time address for answering decisions in your browser",
		Long: `Start mtix serve, then run mtix decisions open yourself in a terminal.
Open the printed address within five minutes. The session lasts up to twelve
hours. The identity comes from decisions.answer_as, then author_id, not --as.
Use --port if more than one server is running for this board. Use --revoke
to end all web answer sessions and pending links for this board, even offline.

Use one machine, one local view of the checkout and one operator store.
Stop all servers before moving or remounting the checkout. A replacement
directory is a separate board. On Windows, use mtix decisions answer.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runDecisionOpen(cmd, port, revoke)
		},
	}
	cmd.Flags().IntVar(&port, "port", 0, "Choose a running local server by port")
	cmd.Flags().BoolVar(&revoke, "revoke", false, "End all web answer sessions and pending links for this board")
	cmd.MarkFlagsMutuallyExclusive("port", "revoke")
	return cmd
}

func runDecisionOpen(cmd *cobra.Command, port int, revoke bool) error {
	if runtime.GOOS == "windows" {
		return errors.New("web answering is not available on Windows yet, use mtix decisions answer")
	}
	board, err := findMtixDir()
	if err != nil {
		return err
	}
	store, err := mtixhttp.NewDecisionSessions(board)
	if err != nil {
		return err
	}
	if revoke {
		return store.Revoke()
	}
	return printDecisionAddress(cmd, store, board, port)
}

func printDecisionAddress(cmd *cobra.Command, store *mtixhttp.DecisionSessions, board string, port int) error {
	env := currentDecisionEnv()
	if ok, _ := env.human(); !ok || !env.promptTTY(cmd.OutOrStdout()) {
		return errors.New("run mtix decisions open yourself at a terminal outside an agent session")
	}
	if cmd.Flags().Changed("as") || app.jsonOutput {
		return errors.New("run mtix decisions open without --as or --json")
	}
	selected := ""
	if cmd.Flags().Changed("port") {
		if port < 1 || port > 65535 {
			return errors.New("--port must be between 1 and 65535")
		}
		selected = strconv.Itoa(port)
	}
	id, err := webAnswerIdentity(board)
	if err != nil {
		return err
	}
	endpoint, err := selectDecisionEndpoint(cmd, store, selected)
	if err != nil {
		return err
	}
	token, err := store.Mint(cmd.Context(), endpoint, id, env.now())
	if err != nil {
		return err
	}
	var visit [32]byte
	_, _ = rand.Read(visit[:])
	address := endpoint.Origin() + "/decisions?open=" + base64.RawURLEncoding.EncodeToString(visit[:]) + "#token=" + token
	if _, err := fmt.Fprintln(cmd.OutOrStdout(), address); err != nil {
		return errors.New("could not print the address; run mtix decisions open again")
	}
	return nil
}

func webAnswerIdentity(board string) (string, error) {
	cfg, err := service.NewConfigService(filepath.Join(board, "config.yaml"))
	if err != nil {
		return "", fmt.Errorf("read decision settings: %w", err)
	}
	id, err := cfg.Get("decisions.answer_as")
	if err != nil {
		return "", fmt.Errorf("read answer identity: %w", err)
	}
	if id == "" {
		id = cfg.AuthorID()
	}
	if strings.TrimSpace(id) == "" || id == "cli" {
		return "", decisionRefused(service.DecisionIdentityRequired, "mtix config set decisions.answer_as <id>", "set an answer identity before opening the page")
	}
	return id, nil
}

func selectDecisionEndpoint(cmd *cobra.Command, store *mtixhttp.DecisionSessions, selected string) (mtixhttp.DecisionEndpoint, error) {
	live, stale, err := store.DiscoverPort(cmd.Context(), selected)
	if err != nil {
		return mtixhttp.DecisionEndpoint{}, err
	}
	if len(stale) != 0 {
		return mtixhttp.DecisionEndpoint{}, fmt.Errorf("a running decision server does not answer on port %s; stop it or try again", strings.Join(stale, ", "))
	}
	if selected != "" && len(live) == 0 {
		return mtixhttp.DecisionEndpoint{}, fmt.Errorf("no decision server on port %s; check --port or start mtix serve", selected)
	}
	ports := make([]string, len(live))
	for n := range live {
		ports[n] = live[n].Port()
	}
	index, err := decisionPort(ports, selected)
	if err != nil {
		return mtixhttp.DecisionEndpoint{}, err
	}
	return live[index], nil
}

func decisionPort(ports []string, selected string) (int, error) {
	if len(ports) == 0 {
		return 0, errors.New("start mtix serve first")
	}
	if selected == "" && len(ports) > 1 {
		return 0, fmt.Errorf("choose a server with --port from: %s", strings.Join(ports, ", "))
	}
	index := -1
	for n, port := range ports {
		if selected != "" && port != selected {
			continue
		}
		if index >= 0 {
			return 0, errors.New("more than one server uses this port; stop one and try again")
		}
		index = n
	}
	if index < 0 {
		return 0, fmt.Errorf("no matching server; choose --port from: %s", strings.Join(ports, ", "))
	}
	return index, nil
}
