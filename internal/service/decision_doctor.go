// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Doctor row ids for decisions on deleted tickets (ADR-008 sections 3.5, 8.3).
const (
	DecisionDoctorDeletedTicketID   = "decisions.deleted-ticket"
	DecisionDoctorTicketUncertainID = "decisions.ticket-uncertain"
)

// Fix texts of the rows in ADR-008 section 8.3. None suggests a restore:
// restore is local in protocol 1 and the predicate ignores it. The uncertain
// row has one text per reason, because the two kinds need different steps
// (MTIX-219.16). Neither offers a withdraw: on a miss the ticket has no live row
// to write it on, and a card closed by a path match refuses it.
const (
	decisionDeletedTicketFix = "Re-raise the decision on a live ticket, or ask the sync owner to suppress the quarantined event (restore is local in protocol 1 and does not help)"
	// A card without a decision key is not replaced: the new card stands beside it.
	decisionUncertainMissFix = "The asker raises the decision again on another live ticket, with the same decision key (--key) if this card has one, so that the new card replaces it; or mtix decisions set-aside <id> (this card stays listed here)"
	// The raise must be on a board that holds the delete, as this one does: it
	// then turns path matching off for that path, and the new card stays open.
	decisionUncertainPathFix = "The asker raises the decision again on the same ticket, on this board, with a new request key (--request-key, fresh by default); this card cannot be withdrawn or set aside, and stays listed here"
)

// Reasons a card is listed by decisions.ticket-uncertain (ADR-008 section 3.5).
const (
	// DecisionUncertainMiss: an open card whose ticket has no live row locally
	// while the predicate is false.
	DecisionUncertainMiss = "ticket_gone_locally_predicate_false"
	// DecisionUncertainPathMatch: a card closed by a path match whose ticket is
	// live locally (a possible false positive).
	DecisionUncertainPathMatch = "matched_by_path_ticket_live"
)

// DecisionDoctorCard is one card listed by a decisions doctor row, in the
// row's data under "decisions" (machine-readable with mtix doctor --json).
type DecisionDoctorCard struct {
	ID      string `json:"id"`
	ShortID string `json:"short_id"`
	// Ticket is the ticket's display path at raise (the request's immutable
	// ticket.paths[0]); the current id may differ after a rename.
	Ticket string `json:"ticket"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

// HasDecisions reports whether the board holds any decision request, so a
// board without decisions keeps its doctor report unchanged.
func (s *DecisionService) HasDecisions(ctx context.Context) (bool, error) {
	ids, err := s.store.ListDecisionIDs(ctx, DecisionFilter{})
	if err != nil {
		return false, fmt.Errorf("list decisions: %w", err)
	}
	return len(ids) > 0, nil
}

// Doctor returns the rows decisions.deleted-ticket and
// decisions.ticket-uncertain, in that order (ADR-008 sections 3.5, 8.3). Each
// card is folded from the journal as every read is, so the rows agree with
// list and show.
func (s *DecisionService) Doctor(ctx context.Context) ([]DoctorResult, error) {
	return s.doctorTickets(ctx, nil)
}

func (s *DecisionService) doctorTickets(ctx context.Context, visit func(loaded)) ([]DoctorResult, error) {
	ids, err := s.store.ListDecisionIDs(ctx, DecisionFilter{})
	if err != nil {
		return nil, fmt.Errorf("list decisions: %w", err)
	}
	slices.SortFunc(ids, compareDecisionIDs)
	deleted, uncertain := []DecisionDoctorCard{}, []DecisionDoctorCard{}
	for _, id := range ids {
		l, lerr := s.loadByID(ctx, id)
		if lerr != nil {
			return nil, lerr
		}
		if visit != nil {
			visit(l)
		}
		if l.card.State == DecisionInvalid && l.card.InvalidReason == "ticket_deleted" {
			deleted = append(deleted, doctorCard(l, ""))
		}
		if reason := uncertainReason(l); reason != "" {
			uncertain = append(uncertain, doctorCard(l, reason))
		}
	}
	return []DoctorResult{
		decisionDoctorRow(DecisionDoctorDeletedTicketID, deleted, "decision(s) on deleted tickets are invalid", decisionDeletedTicketFix),
		decisionDoctorRow(DecisionDoctorTicketUncertainID, uncertain, "decision(s) whose ticket match is uncertain", uncertainFix(uncertain)),
	}, nil
}

// uncertainReason applies the decisions.ticket-uncertain condition. The
// ticket is read through the request event (its current node id), as
// TicketMissing is: no live row means deleted, purged or absent locally.
func uncertainReason(l loaded) string {
	switch {
	case l.card.State == DecisionOpen && l.rec.TicketMissing && !l.card.TicketDeleted:
		return DecisionUncertainMiss
	case l.card.TicketMatchedByPath && !l.rec.TicketMissing:
		return DecisionUncertainPathMatch
	}
	return ""
}

// uncertainFix returns the fix text of the kind the cards have, or both texts,
// each after its kind (the card's reason), when both kinds are listed.
func uncertainFix(cards []DecisionDoctorCard) string {
	fixes := []struct{ kind, text string }{
		{DecisionUncertainMiss, decisionUncertainMissFix},
		{DecisionUncertainPathMatch, decisionUncertainPathFix},
	}
	var texts, named []string
	for _, f := range fixes {
		if slices.ContainsFunc(cards, func(c DecisionDoctorCard) bool { return c.Reason == f.kind }) {
			texts, named = append(texts, f.text), append(named, f.kind+": "+f.text)
		}
	}
	if len(texts) == 1 {
		return texts[0]
	}
	return strings.Join(named, "; ")
}

func doctorCard(l loaded, reason string) DecisionDoctorCard {
	c := DecisionDoctorCard{ID: l.rec.ID, ShortID: DecisionShortID(l.rec.ID), State: string(l.card.State), Reason: reason}
	if r := l.req.Payload.DecisionRequest; r != nil && len(r.Ticket.Paths) > 0 {
		c.Ticket = r.Ticket.Paths[0]
	}
	return c
}

func decisionDoctorRow(id string, cards []DecisionDoctorCard, what, fix string) DoctorResult {
	row := DoctorResult{ID: id, Status: DoctorPass, Detail: "none", Data: map[string]any{"decisions": cards}}
	if len(cards) == 0 {
		return row
	}
	shown := make([]string, 0, min(len(cards), 5))
	for _, c := range cards[:min(len(cards), 5)] {
		shown = append(shown, c.ShortID+" ("+c.Ticket+")")
	}
	row.Status, row.Fix = DoctorWarn, fix
	row.Detail = fmt.Sprintf("%d %s: %v", len(cards), what, shown)
	return row
}
