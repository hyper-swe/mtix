---
description: "Review progress, audit tasks, verify integrity, and check status in MTIX project. Use when checking progress, finding stale work, auditing task completion, or verifying data integrity."
allowed-tools:
  - Bash(mtix *)
  - mcp__mtix__mtix_stats
  - mcp__mtix__mtix_progress
  - mcp__mtix__mtix_stale
  - mcp__mtix__mtix_show
  - mcp__mtix__mtix_list
  - mcp__mtix__mtix_briefing
  - mcp__mtix__mtix_blocked
  - mcp__mtix__mtix_dep_show
  - mcp__mtix__mtix_search
---

# MTIX — Review & Audit

## Context Chain Verification

Before auditing any task, call `mcp__mtix__mtix_context` to understand the full context chain. Verify that each node in the chain adds meaningful detail — gaps in context are compliance gaps.

## Decisions

Attach the evidence to the question, not just to a comment:

`mtix decisions raise PROJ-7 --to maintainer --answerable-by user --question "Accept this change?" --option accept="Accept|Proceed with the change" --option revise="Revise|Return for edits" --link-open review=https://example.org/review/7`

Never include secrets, passwords, tokens, keys or private personal data in the background: every replica receives it.

Use `--link` for a reference, `--link-required` for required evidence and `--link-open` when the answerer must open it first. Inspect the target and revision before answering. Only after opening the first link, declare it with `--opened-link 0` (indices start at zero). The declaration alone does not prove review. Never answer your own request.

## Traceability Audit

Every completed (`done`) task must have:

1. **Test evidence** — tests written, passing, and referenced in a completion comment
2. **Acceptance criteria verification** — each criterion explicitly checked
3. **Context chain completeness** — the assembled prompt from root→node provides enough detail for independent execution
4. **Traceability comment** — linking task → requirement → test → result

Read the comments and review verdicts already on a node with `mtix show <id>`: it prints every annotation, oldest first, with its author and timestamp, marks resolved ones, and shows each annotation's short id as `(id "01ARZ3NDEKTS")` (the first 12 characters; `mtix resolve-annotation <node-id> <short-id>` accepts it, or the full id from `--json`). It normalizes the text it prints (control characters, bidirectional controls, zero-width characters and tag characters (U+E0001, U+E0020-U+E007F) removed, whitespace trimmed; `mtix show --history` follows the same rule), so quote a verdict exactly from `--json`, which gives the complete, unaltered record. `mtix context` includes only unresolved annotations. `list`, `ready`, `search`, `tree`, `progress`, `context`, `create` and `decompose --dry-run` print titles and assignees on one line the same way: controls, escapes, bidirectional overrides and isolates and other invisible format characters are removed, line breaks become spaces, and the directional marks (U+200E, U+200F, U+061C) are kept; use `--json` for the exact text. The plain `mtix inbox` listing and error lines are stripped the same way, but an inbox body and an error keep their line breaks (the body is indented so it cannot pass for another entry); the `mtix context` Assembled Prompt block folds titles, annotation authors and dependency ids onto one line and indents every line of prompts and annotation text. Quote exact text from `--json`.

### Finding Incomplete Tasks
Use `mcp__mtix__mtix_briefing` to review tasks across subtrees — it returns labeled text blocks with prompt and acceptance fields visible. **Do NOT write post-processing stub code** to filter or format mtix output.

```
# Review all done issues under two epics at once
mtix_briefing(under="PROJ-1,PROJ-2", status="done", type="issue", fields="id,title,prompt,acceptance")
```

Use `mcp__mtix__mtix_search` (filters such as `status`, plus `query` words matched against title, description and prompt) to find tasks with missing fields:
- Search for tasks in `done` status that lack comments (missing verification evidence)
- Search for tasks with empty `prompt` or `acceptance` fields (incomplete decomposition)

## Integrity Verification

Run `mtix verify` to check content hash integrity across all nodes.

- **Hash match:** Node data is intact since last write
- **Hash mismatch:** Data corruption detected — escalate immediately. Do NOT modify corrupted nodes. Report the mismatch and the affected node IDs
- Run verification after every import operation
- Run verification as part of regular audit cycles

## Stale Detection

Call `mcp__mtix__mtix_stale` to identify agents that stopped heartbeating.

For each stale agent:
1. Check their claimed work via the stale report
2. Investigate: Did the agent crash? Is it stuck? Is the work partially complete?
3. If the agent is truly gone, the work should be unclaimed and reassigned
4. Document findings via `mcp__mtix__mtix_annotate` on the affected nodes

## Progress Verification

Call `mcp__mtix__mtix_progress` on root nodes to see rollup percentages.

**Critical check:** Verify that the done percentage reflects actual completion, not just state transitions. A task marked `done` with stub implementations is worse than a task marked `open` — it hides incomplete work.

### Red Flags
- Progress shows 100% but acceptance criteria have gaps
- Done tasks with no comments (no verification evidence)
- Done tasks with empty `tests` fields (no test coverage)
- Blocked tasks with no dependency annotations (silent blockers)

## Orphan Detection

Find tasks with incomplete decomposition:
1. Run `mtix tree <id>` to see the hierarchy
2. Look for leaf nodes with only a title (no description, prompt, or acceptance)
3. These are compliance gaps — agents cannot execute tasks without context
4. Flag them for the decomposing agent to complete

## Dependency Graph Validation

Call `mcp__mtix__mtix_dep_show` with the node `id` to review its active blockers:
- Verify all `blocks` dependencies are resolved before dependent work starts
- The tool returns active blockers; use `mtix show <id> --json` to inspect the node and `mtix dep show <id>` to check blockers from the CLI
- Ensure cross-branch dependencies are declared (not implicit)

## Audit Checklist

Run this checklist periodically:

- [ ] `mtix verify` — all content hashes pass
- [ ] `mcp__mtix__mtix_stale` — no unaddressed stale agents
- [ ] `mcp__mtix__mtix_blocked` — all blocked nodes have documented reasons
- [ ] `mcp__mtix__mtix_stats` — overall project health metrics reviewed
- [ ] No leaf nodes with empty prompt/acceptance fields
- [ ] All done tasks have verification comments
