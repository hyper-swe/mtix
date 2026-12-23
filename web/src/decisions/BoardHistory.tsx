import { useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { FilterChips } from "../components/FilterChips";
import { NodeID } from "../components/NodeID";
import { AnswerDetails } from "./CardDetail";
import { answerLabel, answerStatusLabel } from "./answerRules";
import { visitDecision } from "./address";
import type { DecisionsClient, ListParams } from "./api";
import { DecisionNotices, DecisionStatus } from "./DecisionStatus";
import { DecisionTime } from "./DecisionTime";
import { plainText } from "./format";
import type { DecisionCard, DecisionList } from "./types";

const empty = { q: "", project: "", state: "", since: "", until: "" };
type Filters = typeof empty;
const labels = { q: "Search history", project: "Project", state: "State", since: "From", until: "To" };
const fields = Object.keys(labels) as (keyof Filters)[];

function params(filters: Filters): ListParams {
  const { q, since, until, project, state } = filters;
  return {
    view: "history", limit: 50, q: q.trim(), project: project.trim(), state,
    since: since ? new Date(since + "T00:00:00").toISOString() : undefined,
    until: until ? new Date(until + "T23:59:59.999").toISOString() : undefined,
  };
}

export interface HistoryPlace {
  draft: Filters;
  active: Filters;
  page?: DecisionList;
  seen: Set<string>;
  row: string;
  scroll: number;
}

type OpenRow = (id: string) => void;
function HistoryRow({ card, viewer, open }: { card: DecisionCard; viewer?: string; open: OpenRow }) {
  const heading = useId();
  const effective = card.effective_answer;
  const effectiveRecord = effective ? card.answers.find(a => a.id === effective.id) : undefined;
  const answers = effective ? [effective, ...card.answers.filter(a => a.id !== effective.id)] : card.answers;
  const delegated = viewer && effective?.decider.kind === "agent" &&
    (card.to === viewer || card.answerers.includes(viewer));
  return <li>
    <article aria-labelledby={heading} className="px-4 py-3 border-b border-[var(--color-border)] bg-[var(--color-surface)] space-y-2">
      <div className="flex flex-wrap gap-2 items-center text-xs">
        <DecisionStatus card={card} />
        {delegated && <strong>Decided for you</strong>}
        {card.node_id && <NodeID id={plainText(card.node_id)} className="font-mono" />}
        {card.closed_at ? <DecisionTime value={card.closed_at} /> : "Closing time unknown"}
        <button type="button" className="ml-auto max-w-full" data-history-id={card.id} onClick={() => open(card.id)}>Open {plainText(card.short_id)}</button>
      </div>
      <h2 id={heading} className="font-medium">{plainText(card.question) || "Question unavailable"}</h2>
      {viewer && <DecisionNotices card={card} />}
      {!answers.length && <p>No recorded answer.</p>}
      {answers.map(answer => {
        const status = answerStatusLabel(card, answer === effective ? effectiveRecord : answer);
        return <div key={answer.id} className="space-y-1">
          <p><strong>{answerLabel(answer, card.options)}</strong> by {plainText(answer.decider.id)} ({plainText(answer.decider.kind)}, declared)
            {answer.at && <> · <DecisionTime value={answer.at} /></>}{status && <> · {status}</>}</p>
          <AnswerDetails answer={answer} />
        </div>;
      })}
      {card.outcome && <p>Outcome: {plainText(card.outcome.result)} {plainText(card.outcome.refusal?.text)}</p>}
      {card.withdrawn && <p>Withdrawn: {plainText(card.withdrawn.reason_code)} {plainText(card.withdrawn.reason)}</p>}
      {card.superseded_by.length > 0 && <p>Superseded by: {plainText(card.superseded_by.join(", "))}</p>}
      {card.invalid_reason && <p>{plainText(card.invalid_reason)}</p>}
    </article>
  </li>;
}

function Results({ client, filters, restored, place }: {
  client: DecisionsClient;
  filters: Filters;
  restored?: HistoryPlace;
  place: React.MutableRefObject<HistoryPlace>;
}) {
  const [page, setPage] = useState(restored?.page);
  const [request, setRequest] = useState(restored?.page ? null : { cursor: "" });
  const [busy, setBusy] = useState(!restored?.page);
  const [error, setError] = useState("");
  const seen = useRef(new Set(restored?.seen));
  const scope = useRef<{ session?: symbol; viewer?: string } | null>(restored?.page
    ? { session: client.sessionId?.(), viewer: restored.page.viewer?.id } : null);
  useLayoutEffect(() => {
    place.current.page = page;
    place.current.seen = new Set(seen.current);
  }, [page, place]);
  const list = useRef<HTMLUListElement>(null);
  useLayoutEffect(() => {
    if (!restored || !list.current) return;
    const buttons = list.current.querySelectorAll<HTMLButtonElement>("[data-history-id]");
    const button = Array.from(buttons).find(b => b.dataset.historyId === restored.row);
    const root = list.current.closest<HTMLElement>("[data-decisions-scroll]");
    if (root) root.scrollTop = restored.scroll;
    button?.focus({ preventScroll: true });
  }, [restored]);
  useEffect(() => {
    if (!request) return;
    const controller = new AbortController();
    const { signal } = controller;
    const session = client.sessionId?.();
    const { cursor } = request;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const read = async () => {
      if (document.hidden) return;
      document.removeEventListener("visibilitychange", read);
      timer = setTimeout(() => {
        controller.abort();
        setBusy(false);
        setError("History request timed out.");
      }, 30000);
      try {
        const next = await client.list({ ...params(filters), cursor }, signal);
        if (signal.aborted) return;
        const viewer = next.viewer?.id;
        if (session !== client.sessionId?.() || (scope.current &&
          (scope.current.session !== session || scope.current.viewer !== viewer))) {
          setPage(undefined);
          throw new Error("Session changed. Apply filters again to restart.");
        }
        if (next.view !== "history" || !Array.isArray(next.items)) {
          setPage(undefined);
          throw new Error("This server has no history response.");
        }
        if (next.next_cursor && (next.next_cursor === cursor || seen.current.has(next.next_cursor))) {
          throw new Error("The server repeated a page. Apply filters again to restart.");
        }
        scope.current = { session, viewer };
        seen.current.add(cursor);
        setPage(previous => {
          const rows = new Map((previous?.items ?? []).map(card => [card.id, card]));
          for (const card of next.items) rows.set(card.id, card);
          return { ...next, items: [...rows.values()].sort((a, b) => {
            if (!a.closed_at || !b.closed_at) return Number(!a.closed_at) - Number(!b.closed_at);
            return Date.parse(b.closed_at) - Date.parse(a.closed_at);
          }) };
        });
      } catch (e) {
        if (!signal.aborted) setError(plainText(e instanceof Error ? e.message : "History unavailable."));
      } finally {
        clearTimeout(timer);
        if (!signal.aborted) setBusy(false);
      }
    };
    document.addEventListener("visibilitychange", read);
    void read();
    return () => {
      document.removeEventListener("visibilitychange", read);
      clearTimeout(timer);
      controller.abort();
    };
  }, [client, filters, request]);
  const load = () => {
    setError("");
    setBusy(true);
    setRequest({ cursor: page?.next_cursor ?? "" });
  };
  return <>
    {page && <>
      <div className="px-4 py-2 text-xs text-[var(--color-text-secondary)]">
        <button type="button" onClick={() => visitDecision(null)}>{page.awaiting_outcome ?? 0} awaiting outcome · View board</button>
        {Boolean(page.unknown_time_left_out) && <p>{page.unknown_time_left_out} omitted because closing time is unknown.</p>}
      </div>
      <ul ref={list} aria-label="Closed decisions">{page.items.map(card =>
        <HistoryRow key={card.id} card={card} viewer={page.viewer?.id}
          open={id => { place.current.row = id; visitDecision(id); }} />)}</ul>
      {!page.items.length && !page.next_cursor && <p className="flex h-48 items-center justify-center">No closed decisions match.</p>}
    </>}
    <div className="flex flex-wrap gap-2 items-center p-4">
      {busy && <p role="status">Loading history…</p>}
      {error && <p role="alert">{page?.next_cursor && "More decisions exist. "}{error}</p>}
      {!error && page?.next_cursor && <p>More decisions available.</p>}
      {!busy && (error || page?.next_cursor) && <button type="button" onClick={load}>{error ? "Retry" : "Load more"}</button>}
    </div>
  </>;
}

// A browser entry outlives its document. Never restart its key space on reload.
function newEntry() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, "0")).join("");
}

export function BoardHistory({ client, places, shortcuts }: { client: DecisionsClient; places: Map<string, HistoryPlace>; shortcuts: boolean }) {
  const root = useRef<HTMLElement>(null);
  const [restored] = useState(() => places.get(history.state?.decisionEntry));
  const place = useRef<HistoryPlace>(restored ? { ...restored } : {
    draft: empty, active: empty, seen: new Set(), row: "", scroll: 0,
  });
  const [draft, setDraft] = useState(restored?.draft ?? empty);
  const [active, setActive] = useState(restored?.active ?? empty);
  const [revision, setRevision] = useState(0);
  const [error, setError] = useState("");
  useLayoutEffect(() => {
    const previous = history.state?.decisionEntry;
    const entry = typeof previous === "string" && places.has(previous) ? previous : newEntry();
    history.replaceState({ ...history.state, decisionEntry: entry }, "");
    const snapshot = place.current;
    places.set(entry, snapshot);
    const area = root.current?.closest<HTMLElement>("[data-decisions-scroll]");
    if (area) area.scrollTop = snapshot.scroll;
    if (!snapshot.row && document.activeElement === document.body) {
      root.current?.querySelector("h1")?.focus({ preventScroll: true });
    }
    return () => {
      if (area) snapshot.scroll = area.scrollTop;
    };
  }, [place, places]);
  useLayoutEffect(() => {
    place.current.draft = draft;
    place.current.active = active;
  }, [place, draft, active]);
  const apply = (filters: Filters) => {
    const problem = Array.from(filters.q.trim()).length > 200 ? "Search accepts at most 200 characters."
      : filters.until && filters.since > filters.until ? "From must be on or before To." : "";
    setError(problem);
    setDraft(filters);
    if (problem) return;
    place.current.row = "";
    place.current.page = undefined;
    place.current.seen = new Set();
    setActive(filters);
    setRevision(n => n + 1);
  };
  const chips = fields.filter(key => active[key].trim()).map(key => ({
    label: labels[key] + ": " + active[key], onRemove: () => apply({ ...active, [key]: "" }),
  }));
  return <section ref={root} aria-label="History" onKeyDown={e => {
    if (e.target instanceof HTMLElement && e.target.closest("input, select, textarea, [contenteditable]")) {
      e.stopPropagation();
      return;
    }
    if (shortcuts && e.key === "h" && !e.defaultPrevented && !e.nativeEvent.isComposing &&
      !e.metaKey && !e.ctrlKey && !e.altKey && !e.shiftKey) {
      e.preventDefault();
      e.stopPropagation();
      visitDecision(null);
    }
  }}>
    <header className="flex flex-wrap items-center gap-3 px-4 py-2.5 border-b border-[var(--color-border)]">
      <h1 tabIndex={-1} className="font-semibold">Decisions Board · History</h1>
      <button type="button" onClick={() => visitDecision(null)}>Back to list</button>
    </header>
    <form className="flex flex-wrap items-end gap-3 p-4 text-xs [&_label]:grid [&_label]:min-w-0 [&_label]:gap-1 [&_label]:max-w-full
      [&_input]:max-w-full [&_input]:min-w-0 [&_input]:p-2 [&_input]:border [&_input]:border-[var(--color-border)] [&_input]:rounded-md [&_input]:bg-[var(--color-surface)]"
      onSubmit={e => { e.preventDefault(); apply(draft); }}>
      {fields.map(key => {
        const onChange = (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) =>
          setDraft({ ...draft, [key]: e.target.value });
        return <label key={key}>{labels[key]}
          {key === "state" ? <select className="min-w-0 max-w-full border border-[var(--color-border)] bg-[var(--color-surface)] p-2 rounded-md" value={draft[key]} onChange={onChange}>
            <option value="">All closed states</option>
            {["applied", "answered", "withdrawn", "superseded", "invalid"].map(value => <option key={value}>{value}</option>)}
          </select> : <input type={key === "q" ? "search" : key === "project" ? "text" : "date"} value={draft[key]} onChange={onChange} />}
        </label>;
      })}
      <button type="submit">Apply filters</button>
    </form>
    <FilterChips chips={chips} onClearAll={() => apply(empty)} />
    {error ? <p role="alert">{error}</p> : <Results key={revision} filters={active} client={client} restored={revision ? undefined : restored} place={place} />}
  </section>;
}
