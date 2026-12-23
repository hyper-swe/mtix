---
description: "Manage tasks in PROJ project using mtix micro-issue manager. Use for creating, decomposing, claiming, completing tasks, and assembling context chains for agent briefings."
allowed-tools:
  - Bash(mtix *)
  - mcp__mtix__mtix_create
  - mcp__mtix__mtix_show
  - mcp__mtix__mtix_list
  - mcp__mtix__mtix_done
  - mcp__mtix__mtix_claim
  - mcp__mtix__mtix_unclaim
  - mcp__mtix__mtix_context
  - mcp__mtix__mtix_decompose
  - mcp__mtix__mtix_search
  - mcp__mtix__mtix_ready
  - mcp__mtix__mtix_update
  - mcp__mtix__mtix_defer
  - mcp__mtix__mtix_cancel
  - mcp__mtix__mtix_reopen
  - mcp__mtix__mtix_annotate
  - mcp__mtix__mtix_dep_add
  - mcp__mtix__mtix_dep_remove
  - mcp__mtix__mtix_dep_show
  - mcp__mtix__mtix_session_start
  - mcp__mtix__mtix_session_end
  - mcp__mtix__mtix_agent_heartbeat
  - mcp__mtix__mtix_agent_state
  - mcp__mtix__mtix_agent_work
  - mcp__mtix__mtix_stats
  - mcp__mtix__mtix_progress
  - mcp__mtix__mtix_stale
  - mcp__mtix__mtix_blocked
---

# PROJ — mtix Skill

Nonempty agent IDs and assignees must fit in 64 UTF-8 bytes and must not be whitespace-only or contain control or invisible format characters (including bidi controls and zero-width characters). Accepted raw values are preserved unchanged. An empty create assignee means no explicit assignment: parent auto-claim still applies when enabled: the child is claimed for the parent's assignee only when the creator is that assignee, otherwise it is created open and unassigned. Set `MTIX_AUTHOR_ID` or the `author_id` config key to the agent that claimed the parent to inherit its claim on create or decompose. With no supplied or configured author, the child stays open and unassigned even if the recorded creator (`cli` on the CLI or `mcp` on MCP) matches the parent’s assignee. A present empty update assignee clears the assignment; omission preserves it. Claim requires an agent ID. Unclaim acts as the given agent. The CLI uses `--agent`, else `MTIX_AUTHOR_ID`, else the `author_id` config key; MCP uses `agent_id`, with the same fallbacks; REST requires the `X-Agent-ID` header and returns 400 without it; gRPC has no fallback and needs the agent in the request. It is refused when no agent is set. Only the assignee can release a claim unless force is given. This check is a coordination guard on a self-asserted identity (any caller can name the assignee), not authorization. These checks apply to existing CLI, REST, gRPC and MCP inputs; they do not rewrite historical imported or synchronized identities.

This skill enables AI agents to work on the **PROJ** project using mtix task management. Safety-critical operating procedures are baked in as the baseline standard.

## CLI read freshness

CLI board reads retry a busy local sync lock briefly, with a total wait budget of
500 ms. If ownership becomes available during the retry, auto-import checks the
board normally. Persistent contention lets the command read the local cache but
marks JSON responses with `"stale": true` and
`"stale_reason": "sync_lock_busy"`. Object responses retain their existing fields;
array, scalar and null responses are wrapped as
`{"data": <original response>, "stale": true, "stale_reason": "sync_lock_busy"}`.
Fresh reads keep their original shape and omit these fields. One possibly stale
notice also goes to stderr, including protocol and daemon startup when `--json`
is supplied. CLI JSON stdout remains one valid response.

These fields describe read responses only. Successful mutation acknowledgements
omit `stale` and `stale_reason`; their absence on an acknowledgement does not
verify cached read freshness. When a write succeeds despite busy auto-import
ownership, one completion notice says the write succeeded and must not be
repeated. Follow that notice: never repeat a successful write. When the write
itself fails, no completion notice claims it succeeded. A later export or cleanup
error does not undo a successful write.

Check freshness before using task state or assembled context to take an action.
When stale is true, retry the same read after the current owner finishes. Never
delete, replace or unlink `.mtix/data/sync.lock` to bypass its owner, and do not
use `mtix sync --fix` to force a fresh read: it rewrites the pulled board from the
local cache. These fields describe sync-lock contention only; still follow any
other auto-import refusal or warning. Commands that skip automatic import,
including `mtix sync status` and `mtix sync doctor`, do not make this check.

## Waiting for inbox events

An optional background park is `mtix inbox --agent <agent-id> --wait --timeout 0`:
zero has no limit, and already pending events return even if the initial
database lookup outlasts a positive timeout. That lookup remains interruptible
by caller cancellation (CLI SIGINT or SIGTERM). After an empty lookup, waiting
for new events uses only the remaining timeout budget measured from entry.
The timeout is wall-clock time, not run time: on every poll tick (250 ms at first, backing off to 1 s while idle) the wait
ends when either the monotonic elapsed time or the wall-clock elapsed time
reaches the timeout, whichever comes first. The wall clock covers a sleeping
machine (monotonic time pauses), and the monotonic time covers a wall clock
stepped backwards, so a sleeping machine does not stretch it, and an empty wait
exits 5 within about one tick of the deadline (at most 1 s) once the machine is awake. With a
wake policy, a parked wait is cheap: each tick only counts the inbox, and the
full read with the wake policy runs when the counts change and at least every 2
seconds, so a change in hub state, permissions or budget window is noticed
within about 2 seconds. Without a wake policy the wait parks the same way (MTIX-328): a tick stats
the database files and runs the plain inbox list query only after a commit or at
the one-minute safety read, and the session touch is committed at most every 30
seconds. The Claude hook waiter (`mtix hook claude-session`) parks the same way,
but while delivered or held mail is still unacknowledged it re-reads every 2
seconds instead of once a minute.
Events mean exit 0; an empty positive timeout means exit 5; SIGINT or SIGTERM
means exit 7.
A negative timeout is refused. Keep foreground waits within the harness's tool
limits; use an indefinite park only where background tasks are supported. Handle
and ack events explicitly before parking again.

For MCP `mtix_inbox_wait`, explicit `timeout_seconds=0` waits without a limit
until an event or caller cancellation. Omission uses default 60 seconds;
positive values are capped at 60 seconds, and negative values are refused.
Cancellation is an error, and an empty positive timeout returns `[]`.

In `hooks.yaml`, list the decision events you want in `match.events`. Treat each notice as a hint. Make the hook safe to run twice and read the card with `mtix decisions show <id> --json` before acting.

`decision.raised` marks a new request. Each machine sends `decision.answered` for the first valid answer and again for a fresh answer after it sees a refusal reopen the card. A repeated copy does not count. Machines can receive changes in different orders, so the answer they report and the number of notices can differ.

`decision.outcome` marks each distinct outcome when its request and answer are known. If an answer and outcome become known together, the answer notice comes first. Both report the local card state, which can already be `open` or `applied`. Check for `answered` if you need an answer awaiting action.

`decision.conflicted`, `decision.withdrawn` and `decision.superseded` mark changes into those states on this machine. A conflict resolved before it appears here sends no conflict notice.

To replace your open, answered or conflicted card, reuse its decision key with changed content and a new `request_key`. Identical content keeps the current card. Use the original `request_key` only for retries. Omit `supersedes` when raising a decision, even if the list is empty. The service chooses the IDs.

Check decision health with `mtix doctor --json`. See **Decision health checks** in USERMANUAL.md. Leave answers on the `user` channel, and acknowledgements, to the person addressed.

Over MCP, use `mtix_decision_list` and `mtix_decision_show` to read cards. Use `mtix_decision_raise` to ask, `mtix_decision_outcome` to report the result and `mtix_decision_withdraw` to retract. Only an eligible agent on an `answerable_by: any` card may use `mtix_decision_answer`. Writes use the configured author and require a `request_key`; reuse it only to retry the same operation.

## Project prefixes

Project prefixes for local create (CLI, REST, gRPC and MCP) and `mtix init` must match `^[A-Z][A-Z0-9-]{0,19}$`: 1–20 uppercase letters, digits or hyphens, starting with a letter. An underscore or other invalid character returns `INVALID_INPUT` (gRPC: `InvalidArgument`) before a node or sequence is written.

CLI, REST and MCP use the configured primary project when no project is supplied; gRPC requires a project. Validation also checks a defaulted project, the CLI child’s inherited project, and the prefix in every child’s parent ID before sequence allocation. A historical parent ID with an underscore cannot receive a new local child even if the caller supplies a valid project; choose a parent with a valid prefix. Historical sync events can retain underscore prefixes for compatibility; local create validation does not change the sync grammar. Correct an invalid project prefix before retrying.

## Creating classified and assigned work

`mtix create --type` selects the issue type: `bug`, `feature`, `task`, `chore`, `refactor`, `test`, or `doc`. Omission leaves `issue_type` unset; it does not default to `task`. Hierarchy `node_type` is derived from depth independently (epic, story, issue, micro). For a root node created with `mtix create --type bug`, `mtix show` displays `Node type: epic` (the hierarchy tier) and `Issue type: bug` (the work classification set by `--type bug`). `mtix list` also displays both; JSON carries separate fields.

`mtix update TEST-1 --type refactor` changes work classification; `mtix update TEST-1 --type=` clears it. On updates, omission preserves the current classification; an empty string clears it to SQL NULL. CLI, MCP `mtix_update`, REST PATCH and gRPC updates validate the same seven values. Their JSON `issue_type` field may be omitted or null to preserve, or `""` to clear; the proto field uses presence and explicit `ISSUE_TYPE_UNSPECIFIED` to clear. Existing unclassified nodes remain unset; labels do not imply a type. Default node JSON omits an unset `issue_type`; explicit field projections and exports include it as an empty string.

`mtix list --type story --issue-type bug` combines hierarchy and work classification. List `--type` filters `node_type` (epic, story, issue, micro); create/update `--type` sets `issue_type`. List `--issue-type bug,feature` matches either classification and rejects invalid values. Default list text, JSON and `--fields id,node_type,issue_type` expose both classifications. Export/import preserves classified and unset values.

`mtix list --labels desk:now,desk:backlog` filters by label: a node matches when it carries ANY listed label (exact, case-sensitive, comma-separated, colons allowed; blank entries are ignored, an all-blank value means no label filter). `mtix search <words> --labels a,b`, the MCP tools `mtix_list` and `mtix_search` (`labels` argument) and REST `GET /api/v1/search?labels=a,b` behave the same and combine with the other filters by AND. An all-of label filter is not offered; run two queries and intersect only if you need it. `mtix list` returns at most `--limit` rows (default 50, at least 1; `--limit 0` is refused, never "unlimited"): `--json` carries `total`, the match count before the limit, so when `len(nodes) < total` raise `--limit` (for example `--limit 1000`) before concluding a task is absent, and use `mtix stats` for counts.

`mtix board` shows a read-only board with one column per status (open, in_progress, blocked, deferred, done, cancelled, invalidated), a count per column and the nodes in each. `mtix board --under PROJ-1 --labels desk:now,desk:backlog --assignee agent-a --limit 10 --json` narrows it with the same filters as `mtix list` (`--under` includes the named node itself; `--labels` is any-of). `--limit` (default 20, at least 1) caps the items shown per column; each count is always the full total. Empty columns are still listed. Each column is read as a separate query, not from one snapshot, so a node changed while the board is built can show in two columns or in none; run the board again if exact numbers matter. The JSON is `{"columns":[{"name":"open","count":3,"items":[{"id","title","priority","assignee"}]}]}` with `items` always an array and `assignee` an empty string when unassigned; its keys are stable. On a console that is not UTF-8 (`LC_ALL`, `LC_CTYPE` or `LANG` without UTF-8) the table uses plain ASCII markers. The command never writes; use `mtix claim`, `mtix done` and the other commands to change status.

Sync carries classification on `create_node` and on `update_field` with `field_name: "issue_type"` and a JSON string `new_value`; `""` clears it. Apply validates values before writes, deduplication, held-event acknowledgement and LWW comparison, rejecting unknown types and non-string values even when an event loses or is already held. The hub stores and forwards these field events under its envelope checks. Upgrade every replica before emitting classification updates. A 0.5.4 replica quarantines `issue_type` updates and continues pulling other events. These updates remain quarantined until the replica is upgraded. After upgrading, run `mtix sync pull` to retry them automatically; retry runs locally before contacting the hub. Updates that apply successfully leave the quarantine. Use `mtix sync quarantine list` to inspect any events still held.

`mtix create --assign <agent>` creates an open node and claims it atomically, yielding `in_progress` with normal claim activity and agent state. The creator remains the resolved author (`MTIX_AUTHOR_ID`, configured author, then `cli`). An explicit assignee overrides parent auto-claim; without it, a child created under an in_progress parent is claimed for the parent's assignee only when the creator is that assignee (`agent.auto_claim`, on by default); any other creator gets an open, unassigned child that `mtix ready` lists. To hand off, create with `--assign <agent>` or release with `mtix unclaim <id> --reason <text>`. Creation, its sequence allocation and either explicit or parent auto-claim commit together. Any refused create leaves the counter unchanged; a failed claim leaves no node, creation/claim activity or sync events. The next accepted create takes the next consecutive number.

MCP `mtix_create`, REST create and gRPC create accept `issue_type` and `assignee` with the same behavior. MCP accepts an optional `creator` (default `mcp`), REST retains the `X-Agent-ID` author, and gRPC retains `creator`; none uses the assignee as creator. Sync carries issue type as an optional create payload field; older payloads leave the issue type unset. Upgrade every replica before relying on synchronized issue type. A node created while a 0.5.4 replica is attached stays unclassified on that replica after upgrade; already-applied create events are not replayed. Assignment uses the ordinary claim event.


## NON-NEGOTIABLE: Context Chain Traversal

**Before doing ANY work, call `mcp__mtix__mtix_context` with the node ID.** The assembled prompt from root→node IS your complete briefing — business goal, technical scope, exact instructions, acceptance criteria, and test specifications.

- Do NOT work from titles alone
- Do NOT skip this step under any circumstances
- If the assembled context is insufficient to execute independently, STOP and escalate — the parent task decomposition is incomplete

The dot-notation task hierarchy (e.g., `PROJ-1.3.2`) is a context chain:
- **Root** → business goal and constraints
- **Middle levels** → technical approach and scope
- **Leaf** → exact implementation instructions (files, functions, tests)

## NON-NEGOTIABLE: No Code Without a Task

**NEVER write code without a corresponding mtix task.** If no task exists, create one first with `mcp__mtix__mtix_create` — every task must have `description`, `prompt`, and `acceptance` populated with enough detail that a different agent can execute it independently using only the assembled context chain. Apply the completeness test: *"Can an agent with zero conversation history execute this task from the assembled prompt alone?"* This applies to features, bug fixes, refactors, and even one-line changes.

## NON-NEGOTIABLE: Capture the Originating Context

The `prompt` field is where the originating conversation belongs. A future agent picking up the ticket has only the assembled context chain — not your conversation, IDE state, or chat with the user. The `prompt` field MUST include:

- the user's verbatim ask (or faithful paraphrase, attributed),
- every file path, function name, and symbol already discussed in the conversation,
- constraints, edge cases, and rejected approaches surfaced before the ticket was filed,
- pointers to any project skills referenced in the project's `CLAUDE.md` or `AGENTS.md` (e.g., skills for ticket workflows, commit messages, review) — by their documented names; do not invent skill names.

**Lazy-creation failure:** creating a ticket with only `description` and leaving `prompt`, `acceptance`, and `labels` empty. The next agent inherits a title and a sentence — the context chain breaks at the first hop. Populate the originating context before claiming or marking the ticket ready.

## NON-NEGOTIABLE: Parent Selection — Read Before You Nest

Before nesting a ticket under an existing node, call `mcp__mtix__mtix_context` on the candidate parent and scan its description, prompt, and acceptance — not just the title. Title pattern-matching is the canonical parent-selection failure. If the new work does not substantively fit, create a new top-level story instead and link the lineage with `mcp__mtix__mtix_dep_add --type related`.

**Strongly avoid nesting under a `done`, `closed`, or `cancelled` parent.** It drops the parent's progress below 1.0, reopens its rollup, and cascades re-verification onto every completed sibling. This is a warning, not a hard block — corner cases justify deliberate reopening. Default to a new top-level story.

## Execution Workflow

1. **Start session:** `mcp__mtix__mtix_session_start`
2. **Find work:** `mcp__mtix__mtix_ready`
3. **Read context:** `mcp__mtix__mtix_context` — **MANDATORY before every task**
4. **Claim:** `mcp__mtix__mtix_claim`
5. **Send heartbeats** every 5 minutes: `mcp__mtix__mtix_agent_heartbeat`
6. **Execute** following the assembled prompt
7. **Verify** all acceptance criteria before proceeding
8. **Mark done:** `mcp__mtix__mtix_done`
9. **End session:** `mcp__mtix__mtix_session_end`

## Before Marking Done

- All acceptance criteria explicitly verified
- Tests written and passing — no stub implementations
- Independent verification: implementing agent ≠ verifying agent for critical tasks
- Traceability comment added via `mcp__mtix__mtix_annotate` linking task→requirement→test→result
- No functions with "not yet implemented" or placeholder logic

## Decomposition Rules

When creating or decomposing tasks, every leaf node MUST have:
- **description** — scope, constraints, why this task exists
- **prompt** — file paths, function names, API contracts, edge cases, test scenarios
- **acceptance** — testable criteria that define "done"
- **tests** — test function names and scenarios

The completeness test: *"Can an agent execute this task using ONLY the assembled context from root to this node?"*

## Specialized Skills

For deeper guidance, `mtix plugin install` provides role-specific skills:
- **mtix-task-execution.md** — detailed execution protocol with error recovery
- **mtix-planning.md** — decomposition rules and context chain writing guide
- **mtix-review.md** — audit, verification, and progress tracking
- **mtix-multi-agent.md** — agent coordination and handoff protocols
- **mtix-admin.md** — backup, export/import, garbage collection
- **mtix-sync.md** — set up, use, verify and recover the shared sync hub

## Reference Documentation

- [AGENTS.md](AGENTS.md) — full agent operating guide
- [CONTEXT_CHAIN.md](CONTEXT_CHAIN.md) — writing effective task descriptions
- [STATUS_MACHINE.md](STATUS_MACHINE.md) — state transitions
- [WORKFLOWS.md](WORKFLOWS.md) — decompose-claim-done patterns
- [TROUBLESHOOTING.md](TROUBLESHOOTING.md) — common errors and solutions

## Compliance References

Safety-critical compliance mapping guides are available in `.claude/skills/references/`:
- `do-178c-checklist.md` — Aviation (DO-178C DAL A-E)
- `iec-62304-checklist.md` — Medical devices (IEC 62304 Class A-C)
- `nasa-std-8739-checklist.md` — Space systems (NASA-STD-8739.8)
- `mil-std-498-checklist.md` — Defense (MIL-STD-498)

## Watching Task Events

WebSocket subscriptions at `/ws/events` match `under` to the named node and its
dotted descendants on a `.` boundary: `PROJ-1` includes `PROJ-1` and `PROJ-1.2`,
but rejects `PROJ-10` and `PROJ-10.2`. Omitted or empty `under` accepts every node.
A non-empty `events` whitelist must also match; an omitted or empty `events`
list accepts every event type.

Connect a WebSocket client to the local server's `/ws/events` endpoint and send
`{"subscribe":{"under":"PROJ-1","events":["node.updated"]}}` to watch updates
for that task and its descendants. Verify the watch with an event for the named
task or a child; a lookalike sibling must not appear. If expected events are
missing, check both `under` and the non-empty event whitelist before retrying.
