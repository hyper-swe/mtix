// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/stretchr/testify/require"
)

// TestDecisionEveryServiceOwnedCodeIsReached is the MTIX-219.8 acceptance 1
// gate: each ADR-008 section 9.1 code the service owns is driven here, on a
// fresh service, and must come back as exactly that code. It holds no state
// shared with other tests, so it gives the same result alone, in a full run
// and under any -shuffle seed. The wire strings are literals on purpose, so a
// rename of a stable code fails here.
func TestDecisionEveryServiceOwnedCodeIsReached(t *testing.T) {
	ctx := context.Background()
	drive := map[string]func(t *testing.T) error{
		"NOT_FOUND": func(t *testing.T) error {
			svc, _ := newTestDecisionService(t)
			_, err := ans(svc, "d-00000000", "founder", "a1", okAnswer("approve"))
			return err
		},
		"AMBIGUOUS_ID": func(t *testing.T) error {
			svc, st := newTestDecisionService(t)
			seed(t, st, nil)
			seed(t, st, nil)
			_, err := ans(svc, "01900000-", "founder", "a1", okAnswer("approve"))
			return err
		},
		"INVALID_INPUT": func(t *testing.T) error {
			svc, _ := newTestDecisionService(t)
			_, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "T-1", RequestKey: "k1", Request: baseRequest()})
			return err
		},
		"INPUT_REQUIRED": func(t *testing.T) error {
			svc, st := newTestDecisionService(t)
			a := okAnswer("directive")
			a.InputValue = "  "
			_, err := ans(svc, seed(t, st, nil), "founder", "a1", a)
			return err
		},
		"NOTE_REQUIRED": func(t *testing.T) error {
			svc, st := newTestDecisionService(t)
			a := okAnswer("amend")
			a.Note = " "
			_, err := ans(svc, seed(t, st, nil), "founder", "a1", a)
			return err
		},
		"LINK_REQUIRED": func(t *testing.T) error {
			svc, _ := newTestDecisionService(t)
			req := baseRequest()
			req.Links = nil
			req.Category = "gate-2"
			_, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: "k1", Request: req})
			return err
		},
		"LINK_NOT_OPENED": func(t *testing.T) error {
			svc, st := newTestDecisionService(t)
			a := okAnswer("approve")
			a.OpenedLinks = nil
			_, err := ans(svc, seed(t, st, nil), "founder", "a1", a)
			return err
		},
		"CONFLICT": func(t *testing.T) error {
			svc, st := newTestDecisionService(t)
			id := seed(t, st, nil)
			if _, err := ans(svc, id, "founder", "a1", okAnswer("approve")); err != nil {
				return err
			}
			_, err := ans(svc, id, "founder", "a2", okAnswer("amend"))
			return err
		},
		"CONFLICTED": func(t *testing.T) error {
			svc, st := newTestDecisionService(t)
			r := seed(t, st, func(r *model.DecisionRequest) { r.Answerers = []string{"b"} })
			x1 := seedAnswer(t, st, "founder", r, "approve", "")
			seedAnswer(t, st, "b", r, "amend", "n")
			_, err := svc.Outcome(ctx, OutcomeRequest{Ref: r, Author: "agent-a", RequestKey: "o2", Answer: x1, Result: "applied"})
			return err
		},
		"FORBIDDEN_SELF_ANSWER": func(t *testing.T) error {
			svc, st := newTestDecisionService(t)
			_, err := ans(svc, seed(t, st, nil), "agent-a", "a1", okAnswer("approve"))
			return err
		},
		"NOT_AN_ANSWERER": func(t *testing.T) error {
			svc, st := newTestDecisionService(t)
			_, err := ans(svc, seed(t, st, nil), "stranger", "a2", okAnswer("approve"))
			return err
		},
		"USER_CHANNEL_REQUIRED": func(t *testing.T) error {
			svc, st := newTestDecisionService(t)
			a := okAnswer("approve")
			a.Decider.Kind, a.Channel = "agent", "mcp"
			_, err := ans(svc, seed(t, st, nil), "founder", "a3", a)
			return err
		},
		"ATTESTATION_REQUIRED": func(t *testing.T) error {
			svc, st := newTestDecisionService(t)
			a := okAnswer("approve")
			a.Channel = "frontend:acme"
			_, err := ans(svc, seed(t, st, nil), "founder", "a5", a)
			return err
		},
		"NOT_ASKER": func(t *testing.T) error {
			svc, st := newTestDecisionService(t)
			id := seed(t, st, nil)
			a1 := seedAnswer(t, st, "founder", id, "approve", "")
			_, err := svc.Outcome(ctx, OutcomeRequest{Ref: id, Author: "founder", RequestKey: "o1", Answer: a1, Result: "applied"})
			return err
		},
		"IDENTITY_REQUIRED": func(t *testing.T) error {
			svc, _ := newTestDecisionService(t)
			_, err := svc.Raise(ctx, RaiseRequest{Author: "cli", TicketID: "T-1", To: "founder", RequestKey: "k1", Request: baseRequest()})
			return err
		},
		"BUSY": func(t *testing.T) error {
			svc, st := newTestDecisionService(t)
			st.fenceAlwaysMoves = true
			_, err := svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: "k1", Request: baseRequest()})
			return err
		},
		"RATE_LIMITED": func(t *testing.T) error {
			svc, err := NewDecisionService(&fakeDecisionStore{}, DecisionConfig{Now: func() time.Time { return testNow }, RaisePerHour: func() int { return 1 }})
			require.NoError(t, err)
			for _, q := range []string{"first", "second"} {
				req := baseRequest()
				req.Question = q
				_, err = svc.Raise(ctx, RaiseRequest{Author: "agent-a", TicketID: "T-1", To: "founder", RequestKey: "k-" + q, Request: req})
			}
			return err
		},
	}
	for _, c := range closedStateCases() {
		drive[string(c.code)] = func(t *testing.T) error {
			svc, st := newTestDecisionService(t)
			id := seed(t, st, func(r *model.DecisionRequest) { r.Supersedes = nil })
			c.prep(t, st, id)
			_, err := ans(svc, id, "founder", "zz", okAnswer("approve"))
			return err
		}
	}
	owned := []string{"NOT_FOUND", "AMBIGUOUS_ID", "INVALID_INPUT", "INPUT_REQUIRED", "NOTE_REQUIRED", "LINK_REQUIRED", "LINK_NOT_OPENED",
		"CONFLICT", "CONFLICTED", "WITHDRAWN", "SUPERSEDED", "APPLIED", "TICKET_DELETED", "UNSUPPORTED_DECISION",
		"FORBIDDEN_SELF_ANSWER", "NOT_AN_ANSWERER", "USER_CHANNEL_REQUIRED", "NOT_ASKER", "IDENTITY_REQUIRED",
		"ATTESTATION_REQUIRED", "RATE_LIMITED", "BUSY"}
	require.Len(t, owned, 22)
	require.Len(t, drive, 22, "one driver per service-owned code")
	for _, code := range owned {
		t.Run(code, func(t *testing.T) {
			do, ok := drive[code]
			require.True(t, ok, "no driver reaches %s", code)
			err := do(t)
			require.Error(t, err)
			require.Equal(t, DecisionCode(code), DecisionErrorCode(err), err.Error())
		})
	}
	require.Len(t, DecisionAdapterErrors, 7, "22 service-owned plus 7 adapter-owned codes: the 28 of section 9.1 and BUSY (MTIX-219.46)")
}
