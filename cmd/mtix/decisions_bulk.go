// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"time"
)

func (r *decisionRun) bulkClosed(ctx context.Context, raw string) error {
	before, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return fmt.Errorf("--before requires an RFC 3339 timestamp: %w", model.ErrInvalidInput)
	}
	if r.viewer() == "" || !r.canWalk() {
		return fmt.Errorf("bulk acknowledgement needs an identity and a personal terminal without --json: %w", model.ErrInvalidInput)
	}
	all, err := r.fetchDecisions(ctx, service.DecisionFilter{})
	if err != nil {
		return err
	}
	var eligible []service.DecisionView
	for _, v := range all {
		if v.ClosedBefore(before) {
			eligible = append(eligible, v)
		}
	}
	if len(eligible) == 0 {
		fmt.Fprintln(r.out(), "No matching closures.")
		return nil
	}
	loop := decisionLoop{r: r, ctx: ctx, in: bufio.NewReader(r.cmd.InOrStdin())}
	prompt := fmt.Sprintf("Acknowledge %d closures first seen before %s as %s on this machine? [y/N] ", len(eligible), before.UTC().Format(time.RFC3339Nano), format.SafeLine(r.viewer()))
	line, err := loop.ask(prompt)
	if err != nil || line != "y" {
		return errors.New("no closures acknowledged: confirmation declined")
	}
	for i, v := range eligible {
		if err := r.svc.AckClosedBefore(ctx, v, r.viewer(), before); err != nil {
			return fmt.Errorf("acknowledged %d of %d closures: %w", i, len(eligible), err)
		}
	}
	fmt.Fprintf(r.out(), "Acknowledged %d closures.\n", len(eligible))
	return nil
}
