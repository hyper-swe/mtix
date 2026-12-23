---
name: review
description: Review completed work against mtix task acceptance criteria and safety-critical standards.
---

# Code Review with mtix

## Review Process

1. Run `mtix show <id> --json` to read the task's acceptance criteria
   (`mtix show`, `list`, `ready`, `search`, `tree`, `progress`, `context`, `create` and `decompose --dry-run` print titles and assignees on one line: controls, escapes, bidirectional overrides and isolates and other invisible format characters are removed, line breaks become spaces, and the directional marks U+200E, U+200F and U+061C are kept; `--json` is the exact text). The plain `mtix inbox` listing and error lines are stripped the same way, but an inbox body and an error keep their line breaks (the body is indented so it cannot pass for another entry); the `mtix context` Assembled Prompt block folds titles, annotation authors and dependency ids onto one line and indents every line of prompts and annotation text. Quote exact text from `--json`.
2. Run `mtix context <id>` to understand the full context chain
3. Verify each acceptance criterion is met
4. Check test coverage meets thresholds (90% overall)
5. Verify no security vulnerabilities introduced

## Decisions

Attach the evidence to the question, not just to a comment:

`mtix decisions raise PROJ-7 --to maintainer --answerable-by user --question "Accept this change?" --option accept="Accept|Proceed with the change" --option revise="Revise|Return for edits" --link-open review=https://example.org/review/7`

Never include secrets, passwords, tokens, keys or private personal data in the background: every replica receives it.

Use `--link` for a reference, `--link-required` for required evidence and `--link-open` when the answerer must open it first. Inspect the target and revision before answering. Only after opening the first link, declare it with `--opened-link 0` (indices start at zero). The declaration alone does not prove review. Never answer your own request.

## Verification Checklist

- All acceptance criteria satisfied
- Tests pass with race detector: `go test ./... -race`
- Linter clean: `golangci-lint run`
- No SQL injection vectors (parameterized queries only)
- Error handling: all errors checked and wrapped with context
- No global state introduced
