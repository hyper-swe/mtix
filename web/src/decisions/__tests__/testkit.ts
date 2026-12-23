/** Shared fixtures: a card builder and a stub REST server for the real client (MTIX-219.20). */
import { createDecisionsClient } from "../api";
import type { DecisionCard, DecisionList } from "../types";

export const NOW = "2026-10-30T09:15:12Z";

export function makeCard(over: Partial<DecisionCard> = {}): DecisionCard {
  return {
    schema: "mtix.decision/1", id: "0192f3a0-0000-7000-8000-000000000001", short_id: "d-7f3a91c2", state: "open",
    flags: [], view_flags: [], node_id: "MTIX-187.4", asker: { id: "hyperswe-1a2b3c4d5e6f", kind: "agent" },
    to: "founder", answerers: [], answerable_by: "user", question: "Merge the run for MTIX-187.4 into main?",
    context: "Round 3 green. 4/4 stories MET.", recommend: { option: "approve", reason: "all criteria met" },
    options: [
      { id: "approve", label: "approve", consequence: "Merge into local main." },
      { id: "directive", label: "directive", input: { type: "text", required: true } },
      { id: "decline", label: "decline", note_required: true },
    ],
    links: [], missing_required_links: [], deadline: "2026-10-30T12:00:00Z", category: "gate-2", source: { app: "hyperswe" },
    requires_outcome: true, raised_at: "2026-10-30T07:01:12Z", effective_answer: null, agreeing_answers: [],
    conflicting_answers: [], refused_answers: [], answers: [], outcome: null, withdrawn: null, superseded_by: [],
    invalid_reason: null, now: NOW, timeline: [{ event_id: "0192f3a0-0000-7000-8000-000000000001", kind: "request", author: "hyperswe-1a2b3c4d5e6f", at: "2026-10-30T07:01:12Z" }],
    ...over,
  };
}

export function envelope(items: DecisionCard[], over: Partial<DecisionList> = {}): DecisionList {
  return { items, next_cursor: "", now: NOW, viewer: { id: "founder", kind: "user", channel: "web" }, legacy: [], ...over };
}

export interface Call { method: string; url: string; headers: Record<string, string>; body: unknown }

/** A stub of the REST server: handler returns [status, body, headers?]. */
export function stubServer(handler: (c: Call) => [number, unknown, Record<string, string>?]) {
  const calls: Call[] = [];
  const fetchImpl = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const call: Call = { method: init?.method ?? "GET", url: String(input), headers: (init?.headers ?? {}) as Record<string, string>,
      body: init?.body ? JSON.parse(String(init.body)) : undefined };
    calls.push(call);
    const [status, body, headers] = handler(call);
    return new Response(status === 304 ? null : JSON.stringify(body), { status, headers: { "Content-Type": "application/json", ...headers } });
  }) as typeof fetch;
  const store = new Map<string, string>();
  const storage = { getItem: (k: string) => store.get(k) ?? null, setItem: (k: string, v: string) => void store.set(k, v) };
  const client = createDecisionsClient({ apiBase: "", fetchImpl, storage });
  return { calls, client, fetchImpl, storage };
}

/** Read the visible wording separately from the screen-reader boundaries. */
export function visibleCopy(node: Element | null | undefined) {
  if (!node) throw Error("Missing element");
  const copy = node.cloneNode(true) as Element;
  copy.querySelectorAll(".mtix-d-sr").forEach(marker => marker.remove());
  return copy.textContent?.replace(/\s+/g, " ").trim();
}
