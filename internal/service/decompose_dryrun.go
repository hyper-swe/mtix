// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"fmt"

	"github.com/hyper-swe/mtix/internal/model"
)

// ProposedNode represents a node that would be created by a decompose operation
// but has not been persisted. Used by dry-run to preview the proposed tree.
type ProposedNode struct {
	ID          string          `json:"id"`
	ParentID    string          `json:"parent_id"`
	Title       string          `json:"title"`
	Description string          `json:"description,omitempty"`
	Prompt      string          `json:"prompt,omitempty"`
	Acceptance  string          `json:"acceptance,omitempty"`
	Priority    model.Priority  `json:"priority,omitempty"`
	Labels      []string        `json:"labels,omitempty"`
	IssueType   model.IssueType `json:"issue_type,omitempty"`
	// Provisional is true when the child will be born with a uid-tailed id
	// (a relay is attached, or the hub is unreachable). Its real id is minted
	// on creation, so ID carries a placeholder segment (FR-21 §7).
	Provisional bool `json:"provisional,omitempty"`
}

// provisionalPreviewSegment stands in for the uid segment a provisional child
// receives when it is created; the dry run never mints a uid.
const provisionalPreviewSegment = model.UIDSegmentMarker + "<new>"

// DecomposeDryRun validates the decompose inputs and computes the proposed
// child nodes without writing anything to the store. It performs all the
// same validation as Decompose (parent exists, parent not terminal, titles
// valid) but uses GetDirectChildren to count existing siblings instead of
// calling NextSequence, which would mutate the sequence counter.
//
// Returns ErrNotFound if the parent does not exist.
// Returns ErrInvalidInput if the parent is terminal, children are empty,
// or any child has an invalid title.
func (svc *NodeService) DecomposeDryRun(
	ctx context.Context, parentID string, children []DecomposeInput,
) ([]ProposedNode, error) {
	// Validate all children upfront (shared rule, MTIX-279).
	if err := ValidateDecomposeChildren(children); err != nil {
		return nil, err
	}

	// The dry run writes nothing, so a stale parent read here can only give a
	// stale preview. Proven by
	// TestDecomposeDryRun_ParentCancelledBetweenReadAndWrite_WritesNothing
	// (MTIX-151).
	// Verify parent exists and is not in terminal status (FR-3.9).
	parent, err := svc.store.GetNode(ctx, parentID)
	if err != nil {
		return nil, fmt.Errorf("get parent %s: %w", parentID, err)
	}
	if parent.Status.IsTerminal() {
		return nil, fmt.Errorf(
			"cannot decompose under %s parent %s: %w",
			parent.Status, parentID, model.ErrInvalidInput,
		)
	}

	// Count existing children to compute proposed IDs without mutating sequences.
	existing, err := svc.store.GetDirectChildren(ctx, parentID)
	if err != nil {
		return nil, fmt.Errorf("get existing children of %s: %w", parentID, err)
	}
	nextSeq := len(existing) + 1

	provisional := svc.provisionalUnder(parentID)
	proposed := make([]ProposedNode, len(children))
	for i, child := range children {
		id := model.BuildID(parent.Project, parentID, nextSeq+i)
		if provisional {
			id = parentID + "." + provisionalPreviewSegment
		}
		proposed[i] = ProposedNode{
			ID:          id,
			Provisional: provisional,
			ParentID:    parentID,
			Title:       child.Title,
			Description: child.Description,
			Prompt:      child.Prompt,
			Acceptance:  child.Acceptance,
			Priority:    child.Priority,
			Labels:      child.Labels,
			IssueType:   child.IssueType,
		}
	}

	return proposed, nil
}
