// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
	"io"
	"time"
)

type legacyEntry struct {
	ID     string    `json:"event_id"`
	Node   string    `json:"node_id"`
	Author string    `json:"author"`
	To     string    `json:"to"`
	At     time.Time `json:"at"`
	Text   string    `json:"text"`
	Reply  string    `json:"reply_hint"`
}

func (r *decisionRun) listLegacy(ctx context.Context, o decisionListOpts, f service.DecisionFilter) error {
	if o.state != "" || o.category != "" || o.key != "" || o.closedUnacked {
		return fmt.Errorf("--legacy cannot filter by card state, category, key or acknowledgement: %w", model.ErrInvalidInput)
	}
	now := r.env.now()
	rows, err := service.NewSQLiteDecisionStore(app.store).LegacyList(ctx, now, app.configSvc.DecisionsLegacyWindow(), f.Addressee)
	if err != nil {
		return err
	}
	doc := decisionListJSON{Schema: "mtix.decision-list/1", Items: []decisionCardJSON{}, Now: now, Viewer: r.viewerJSON(), Legacy: []legacyEntry{}}
	for _, e := range rows {
		if !e.At.Before(f.Since) {
			doc.Legacy = append(doc.Legacy, legacyEntry{e.EventID, e.Ticket, e.Asker, e.To, e.At, e.Body, e.Reply})
		}
	}
	doc.Count = len(doc.Legacy)
	if o.count {
		return r.emit(map[string]int{"count": doc.Count}, func(w io.Writer) { fmt.Fprintln(w, doc.Count) })
	}
	return r.emit(doc, func(w io.Writer) {
		fmt.Fprintf(w, "Legacy requests (read-only): %d\n", doc.Count)
		for _, e := range doc.Legacy {

			fmt.Fprintf(w, "%s from %s to %s: %s\n%s\n", format.SafeLine(e.Node), format.SafeLine(e.Author), format.SafeLine(e.To), format.SafeLine(e.Text), format.SafeLine(e.Reply))
		}
	})
}
