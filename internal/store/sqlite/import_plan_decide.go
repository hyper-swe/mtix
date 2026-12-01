// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"fmt"
)

// planUIDAdoptions lists every local task a merge gives the file's uid: a file
// node that carries a uid, at an id where a local node holding another uid, or
// none, ends once the planned moves are applied (planUIDAdoptions,
// MTIX-95.31.6). Run after every rewrite of the file.
func (p *ImportPlan) planUIDAdoptions(ctx context.Context) error {
	if p.opts.Mode != ImportModeMerge {
		return nil
	}
	for ord := 0; ord < p.st.NodeCount(); ord++ {
		f, err := p.incomingAt(ctx, ord)
		if err != nil {
			return err
		}
		if f.fUID == "" {
			continue
		}
		l, held, err := p.localBy(ctx, localByFinal, f.fID)
		if err != nil {
			return err
		}
		if !held || l.uid0 == f.fUID {
			continue
		}
		row := p.counts[secAdoption] // the place this adoption takes in the report
		if err := p.add(ctx, secAdoption, reportRow{c: [5]string{f.fID, l.uid0, f.fUID, l.title, f.title}}); err != nil {
			return err
		}
		if err := p.noteBatch(ctx, row, &l, &f); err != nil {
			return err
		}
	}
	return p.flagSwaps(ctx)
}

// noteBatch counts the adoption at report place row in its same-second batch
// when swapBatch.counts says so, and keeps it, with whether its titles
// differ, for flagSwaps (swapSuspect, MTIX-95.31.19.15).
func (p *ImportPlan) noteBatch(ctx context.Context, row int, l *planLocal, f *inNode) error {
	b := batchOf(f.project, f.fParent, pairSide{l.createdAt, l.title}, pairSide{f.createdAt, f.title})
	if b.key == "" {
		return nil
	}
	if b.counts() {
		if _, err := p.q.ExecContext(ctx, planBatchNoteSQL, b.key); err != nil {
			return fmt.Errorf("record a same-second batch: %w", err)
		}
	}
	if _, err := p.q.ExecContext(ctx, planSuspectAddSQL, row, b.key, boolInt(b.titlesDiffer)); err != nil {
		return fmt.Errorf("record an adoption in a same-second batch: %w", err)
	}
	return nil
}

// flagSwaps marks, in the report rows, each adoption swapSuspect names, a page
// of the recorded ones at a time (MTIX-95.31.19.15).
func (p *ImportPlan) flagSwaps(ctx context.Context) error {
	for after := -1; ; {
		suspects, err := p.suspectPage(ctx, after)
		if err != nil {
			return err
		}
		for _, s := range suspects {
			if !swapSuspect(s.titlesDiffer, s.size) {
				continue
			}
			if _, err := p.q.ExecContext(ctx, planFlagSwapSQL, int(secAdoption), s.row); err != nil {
				return fmt.Errorf("flag an adoption: %w", err)
			}
		}
		if len(suspects) < reportPageRows {
			return nil
		}
		after = suspects[len(suspects)-1].row
	}
}

// suspect is an adoption in a same-second batch: its report place, whether its
// two titles differ and the number of adoptions the batch counts.
type suspect struct {
	row          int
	titlesDiffer bool
	size         int
}

// suspectPage reads one page of the recorded adoptions in a same-second batch
// after report place after, and closes the cursor before returning.
func (p *ImportPlan) suspectPage(ctx context.Context, after int) ([]suspect, error) {
	rows, err := p.q.QueryContext(ctx, planSuspectPageSQL, after, reportPageRows)
	if err != nil {
		return nil, fmt.Errorf("read the adoptions in a same-second batch: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var page []suspect
	for rows.Next() {
		var s suspect
		if err := rows.Scan(&s.row, &s.titlesDiffer, &s.size); err != nil {
			return nil, fmt.Errorf("read the adoptions in a same-second batch: %w", err)
		}
		page = append(page, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the adoptions in a same-second batch: %w", err)
	}
	return page, nil
}

// refuseUnconfirmed returns ErrImportConfirmationRequired naming the local
// renumbers and the adoptions swapSuspect flagged (refuseUnconfirmed,
// MTIX-95.31.19.15), so a merge that holds both says both.
func (p *ImportPlan) refuseUnconfirmed(ctx context.Context) error {
	var pairs []sameSecondPair
	err := p.eachPlanRow(ctx, secAdoption, func(r reportRow) error {
		if r.n == 1 {
			pairs = append(pairs, sameSecondPair{id: r.c[0], localTitle: r.c[3], fileTitle: r.c[4]})
		}
		return nil
	})
	if err != nil {
		return err
	}
	return refuseUnconfirmed(p.counts[secLocalRenumber], pairs)
}

// requireConfirmation returns ErrImportConfirmationRequired, before anything
// is written, when the plan renumbers without confirm: a local task
// (MTIX-95.31.4), an adoption that may overwrite a task with another
// (MTIX-95.31.19.15), or an incoming provisional node while the store holds
// nodes (ADR-003 §6).
func (p *ImportPlan) requireConfirmation(ctx context.Context) error {
	if p.opts.Confirm {
		return nil
	}
	if err := p.refuseUnconfirmed(ctx); err != nil { // MTIX-95.31.4, MTIX-95.31.19.15
		return err
	}
	if p.counts[secRemap] == 0 {
		return nil
	}
	empty, err := p.s.storeIsEmpty(ctx)
	if err != nil {
		return err
	}
	if !empty {
		return fmt.Errorf("%d provisional node(s) would be renumbered in a live store; "+
			"re-run with confirmation: %w", p.counts[secRemap], ErrImportConfirmationRequired)
	}
	return nil
}
