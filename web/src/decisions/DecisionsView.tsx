/**
 * The Decisions list (ADR-008 sections 2.1, 2.3, 7): a ul of articles sorted
 * conflicted, overdue, oldest; sections for closed without your answer, needs
 * attention, set aside, decided for you, legacy comments and history. The list
 * never reorders under focus: new cards wait behind a "N new, show" button.
 * Implements MTIX-219.20 (B3).
 */
import { type KeyboardEvent, useEffect, useId, useMemo, useRef, useState } from "react";
import type { DecisionsClient } from "./api";
import { useDecisionFocus } from "./useDecisionFocus";
import { CardDetail } from "./CardDetail";
import { formatAge, overdueBy, plainText } from "./format";
import { pageBindings, type ViewWindow } from "./pageBinding";
import { groupCards, needsYourAnswer, pinnedSections, type Sections, stateWord, waitingForViewer } from "./grouping";
import type { DecisionCard, DecisionList } from "./types";
import { useDecisions, type Transport } from "./useDecisions";

export interface DecisionsViewProps {
  client: DecisionsClient;
  filterTo?: string;
  filterKeyPrefix?: string;
  mode?: "list" | "card";
  decisionId?: string;
  transport?: Transport;
  pollInterval?: number;
  wsFactory?: (url: string) => WebSocket;
  wsUrl?: string;
  host?: Element | null;
  activityWindow?: ViewWindow;
  onOpen?: (id: string) => void;
  onAnswered?: (id: string) => void;
}

function sharedLabels(cards: DecisionCard[]) {
  const seen = new Set<string>();
  const shared = new Set<string>();
  for (const card of cards) {
    if (seen.has(card.short_id)) shared.add(card.short_id);
    seen.add(card.short_id);
  }
  return shared;
}

function Row({ c, now, onOpen, viewer, shared }: { shared: ReadonlySet<string>; viewer?: string; c: DecisionCard; now?: string; onOpen: (id: string) => void }) {
  const heading = useId();
  const description = useId();
  const twin = shared.has(c.short_id);
  const late = overdueBy(c.deadline, now);
  const rec = c.options.find(o => o.id === c.recommend?.option);
  const age = formatAge(c.raised_at, now);
  return (
    <li>
      <article data-decision-id={c.id} aria-describedby={description} aria-labelledby={heading} tabIndex={0} data-testid={`card-${twin ? c.id : c.short_id}`}
        onKeyDown={(e) => { if (e.key === "Enter" && e.target === e.currentTarget &&
          !e.nativeEvent.isComposing && !e.altKey && !e.ctrlKey && !e.metaKey && !e.shiftKey) onOpen(c.id); }}>
        <h3 id={heading}>{plainText(c.question) || "(no question)"}</h3>
        <p><strong>{stateWord(c)}</strong> · {age ? age + " ago" : "Age unknown"} · {" "}
          {c.deadline ? <time dateTime={c.deadline} aria-label={`Deadline ${c.deadline}`}>Due {c.deadline}</time> : "No deadline"}
          {late && <strong> OVERDUE by {late}</strong>}</p>
        {waitingForViewer(c, viewer) && <p>Waiting for your answer</p>}
        <p id={description}>Asked by {plainText(c.asker.id)} ({plainText(c.asker.kind)}, declared)
          {c.node_id && ` · ${plainText(c.node_id)}`} · {c.options.length} {c.options.length === 1 ? "option" : "options"}</p>
        <p>{c.recommend ? `Recommended: ${plainText(rec?.label ?? c.recommend.option)}` : "No recommendation"}</p>
        <button type="button" onClick={() => onOpen(c.id)}>Open {plainText(c.short_id)}{twin && ` (${plainText(c.id)})`}</button>
      </article>
    </li>
  );
}

function Section({ shared, viewer, title, cards, now, onOpen, expanded, toggle }: {
  shared: ReadonlySet<string>; viewer?: string; expanded: Set<string>; toggle: (title: string) => void; title: string; cards: DecisionCard[]; now?: string; onOpen: (id: string) => void }) {
  const shown = expanded.has(title);
  if (cards.length === 0) return null;
  return (
    <section aria-label={title}>
      <h2>{title} ({cards.length})</h2>
      <button type="button" aria-label={(shown ? "Hide " : "Show ") + title} aria-expanded={shown} data-section={title} onClick={() => toggle(title)}>{shown ? "hide" : "show"}</button>
      {shown && <ul>{cards.map((c) => <Row shared={shared} viewer={viewer} key={c.id} c={c} now={now} onOpen={onOpen} />)}</ul>}
    </section>
  );
}

function useFrozenOrder(cards: DecisionCard[], ready: boolean, resetKey: string) {
  const [order, setOrder] = useState<string[] | null>(null);
  // A new filter is a new list: reveal it at once instead of calling it new cards.
  useEffect(() => { setOrder(null); }, [resetKey]);
  useEffect(() => {
    if (!ready) return;
    // A row returning after removal must be revealed before it can move focus.
    const present = new Set(cards.map(c => c.id));
    setOrder(previous => previous === null ? [...present] : previous.filter(id => present.has(id)));
  }, [cards, ready, resetKey]);
  const known = new Set(order ?? []);
  const fresh = order === null ? [] : cards.filter((c) => !known.has(c.id));
  const shownCards = order === null ? cards : cards.filter(c => known.has(c.id));
  return { shownCards, fresh, reveal: () => setOrder(cards.map((c) => c.id)) };
}

type Loaded = DecisionsViewProps & ReturnType<typeof useDecisions> & { list: DecisionList };

function Detail(p: Loaded & { backToList: () => void }) {
  const { queue, epoch, card, error, list } = p;
  const back = p.mode === "card" ? undefined : p.backToList;
  if (!card) return <>
    {back && <button type="button" onClick={back}>Back to list</button>}
    <p role={error ? "alert" : "status"}>{error ? plainText(error.message) : "Loading decision"}</p>
  </>;
  const refresh = (at: number) => { if (queue.owns(epoch)) queue.written(at); };
  return <>
    {error && <p role="alert">Stale decision: {plainText(error.message)}</p>}
    <CardDetail key={card.id} card={{ ...card, now: list.now ?? card.now }} client={p.client}
      viewerId={list.viewer?.id} onBack={back} onRefresh={refresh}
      blocked={p.blocked || queue.writing(card.id)} writable={() => queue.writable(epoch, card.id)}
      submission={queue.submission(card.id)} canRetry={!p.blocked && queue.submission(card.id)?.phase === "retry"}
      postAnswer={review => queue.submit(epoch, card.id, review, at => {
        if (!queue.owns(epoch)) return;
        p.onAnswered?.(card.id);
        refresh(at);
      })} />
  </>;
}

export function DecisionsView(p: DecisionsViewProps) {
  // A filter reset or session exchange is not another human open.
  const [localWindow] = useState<ViewWindow>(() => ({}));
  const activityWindow = p.activityWindow ?? localWindow;
  return <ScopedView key={JSON.stringify([p.mode, p.decisionId, p.filterTo, p.filterKeyPrefix])} {...p} activityWindow={activityWindow} />;
}

function ScopedView(p: DecisionsViewProps & { activityWindow: ViewWindow }) {
  const { client } = p;
  const params = useMemo(() => ({ to: p.filterTo }), [p.filterTo]);
  const state = useDecisions({ client, params, activityWindow: p.activityWindow, host: p.host, transport: p.transport, initial: p.mode === "card" ? p.decisionId : undefined,
    prefix: p.filterKeyPrefix, pollInterval: p.pollInterval, wsFactory: p.wsFactory, wsUrl: p.wsUrl });
  const list = state.list;
  useEffect(() => {
    if (p.host) pageBindings.get(p.host)?.count(list ? needsYourAnswer(list.items, list.viewer?.id) : 0);
  }, [p.host, list]);
  return <>
    {list ? <Viewer key={state.epoch} {...p} {...state} list={list} /> :
      <p role={state.error ? "alert" : "status"}>
        {state.error ? plainText(state.error.message) : state.paused ? "Refresh to load decisions." : p.mode === "card" ? "Loading decision" : "Loading decisions"}
      </p>}
    {(list || state.error || state.paused) && <p>{state.paused && <span role="status">Updates paused. </span>}
      <button type="button" onClick={state.queue.manual}>Refresh</button>
    </p>}
  </>;
}

function LastSync({ list, viewVisible, sampledAt }: Pick<Loaded, "list" | "viewVisible" | "sampledAt">) {
  const synced = list.synced_at;
  const [at, setAt] = useState(Date.now);
  useEffect(() => {
    if (!synced || !viewVisible) return;
    const update = () => setAt(Date.now());
    update();
    const timer = setInterval(update, 1000);
    return () => clearInterval(timer);
  }, [synced, viewVisible, sampledAt]);
  if (!synced) return null;
  const server = Date.parse(list.now ?? "");
  const date = new Date(server + Math.max(0, at - (sampledAt ?? at)));
  const age = Number.isFinite(date.getTime()) ? formatAge(synced, date.toISOString()) : "";
  return <p>last synced <time aria-label={synced} dateTime={synced}>
    {age ? age + " ago" : plainText(synced)}
  </time></p>;
}

function Viewer(p: Loaded) {
  const { list, error, queue, selected } = p;
  const [focusedOrder, setFocusedOrder] = useState<Sections | null>(null);
  const { root, track, enter, back } = useDecisionFocus(selected);
  const [expanded, setExpanded] = useState(new Set<string>());
  const toggle = (title: string) => setExpanded(previous => {
    const next = new Set(previous);
    if (!next.delete(title)) next.add(title);
    return next;
  });
  const [enabled, setEnabled] = useState(true);
  const [help, setHelp] = useState(false);
  const [history, setHistory] = useState(false);
  const cards = useMemo(() => (list?.items ?? []).filter((c) => !p.filterKeyPrefix || (c.key ?? "").startsWith(p.filterKeyPrefix)), [list, p.filterKeyPrefix]);
  const { shownCards, fresh, reveal } = useFrozenOrder(cards, list !== null, `${p.filterTo ?? ""}|${p.filterKeyPrefix ?? ""}`);
  const announced = useRef(new Set<string>());
  const [live, setLive] = useState("");
  useEffect(() => {
    const newly = cards.filter((c) => c.state === "conflicted" && !announced.current.has(c.id));
    newly.forEach((c) => announced.current.add(c.id));
    if (newly.length > 0) setLive(`${newly.length} conflicted decision${newly.length > 1 ? "s" : ""}: ${newly.map((c) => c.short_id).join(", ")}`);
  }, [cards]);

  const open = (id: string) => { enter(id); setFocusedOrder(null); queue.select(id); p.onOpen?.(id); };
  const keys = (event: KeyboardEvent<HTMLDivElement>) => {
    const target = event.target;
    if (!(target instanceof HTMLElement) || event.metaKey || event.altKey || event.ctrlKey || event.nativeEvent.isComposing) return;
    if (target.closest("textarea, select, input:not([type=radio]), [contenteditable]")) {
      // The page outside a shadow root otherwise sees the host, not the editor.
      if (event.key.length === 1) event.stopPropagation();
      return;
    }
    if (!enabled || event.defaultPrevented || (event.shiftKey && event.key !== "?")) return;
    const area = event.currentTarget;
    const rows = Array.from(area.querySelectorAll<HTMLElement>("article[data-decision-id]"));
    const row = target.closest<HTMLElement>("article[data-decision-id]");
    const options = area.querySelectorAll<HTMLInputElement>('input[type="radio"]:enabled');
    if (event.key === "?") setHelp(value => !value);
    else if (!selected && event.key === "h") setHistory(value => !value);
    else if (!selected && (event.key === "j" || event.key === "k")) {
      const at = row ? rows.indexOf(row) : -1;
      const index = event.key === "j" ? Math.min(rows.length - 1, at + 1) : at < 0 ? rows.length - 1 : Math.max(0, at - 1);
      rows[index]?.focus();
    } else if (selected && event.key === "a") {
      (area.querySelector<HTMLInputElement>("input[type=radio]:checked:enabled") ?? options[0]
        ?? area.querySelector("textarea"))?.focus();
    } else if (selected && /^[1-9]$/.test(event.key)) {
      const choice = options[Number(event.key) - 1];
      if (!choice) return;
      choice.focus();
      choice.click();
    } else return;
    event.preventDefault();
    event.stopPropagation();
  };
  const settings = <section aria-label="Settings">
    <label><input type="checkbox" checked={enabled} onChange={e => setEnabled(e.target.checked)} /> Keyboard shortcuts</label>
    <button type="button" aria-expanded={help} onClick={() => setHelp(value => !value)}>Keyboard help</button>
    {help && <section aria-label="Keyboard help">
      In the list, use j and k to move, Enter to open, and h to toggle history.
      On a card, use a to focus the answer, 1–9 to choose, and Ctrl+Enter to review before sending.
      Press ? to toggle help. Single keys do not apply while typing.
    </section>}
  </section>;
  if (selected) {

    return <div ref={root} tabIndex={-1} onKeyDown={keys}>
      <Detail {...p} backToList={() => { back(); queue.select(null); }} />
      <LastSync list={list} viewVisible={p.viewVisible} sampledAt={p.sampledAt} />
      {settings}
    </div>;
  }
  const g = focusedOrder ? pinnedSections(focusedOrder, shownCards) : groupCards(shownCards, list.now);
  const shared = sharedLabels(shownCards);
  const legacy = list?.legacy ?? [];
  return (
    <div ref={root} tabIndex={-1} className="mtix-d-list" onKeyDown={keys}
      onKeyDownCapture={e => {
        if (!enabled && e.key === "Enter" && (e.target as HTMLElement).matches("article")) e.stopPropagation();
      }}
      onFocus={e => {
        if (e.target !== e.currentTarget) track(e.target);
        setFocusedOrder(current => current ?? g);
      }}
      onBlur={e => { if (!e.currentTarget.contains(e.relatedTarget)) setFocusedOrder(null); }}>
      <h1 tabIndex={-1}>Decisions</h1>
      {error && <p role="alert">Could not refresh: {plainText(error.message)}</p>}
      <LastSync list={list} viewVisible={p.viewVisible} sampledAt={p.sampledAt} />
      <div role="status" aria-live="polite" data-testid="live-region">{live}{fresh.length > 0 && <span> {fresh.length} new decisions</span>}</div>
      {fresh.length > 0 && <button data-reveal="" type="button" onClick={() => { setFocusedOrder(null); reveal(); }}>{fresh.length} new, show</button>}

      {list && g.open.length === 0 && <p>No open decisions.</p>}
      <ul aria-label="Open decisions">{g.open.map((c) => <Row shared={shared} viewer={list.viewer?.id} key={c.id} c={c} now={list?.now} onOpen={open} />)}</ul>
      <Section shared={shared} viewer={list.viewer?.id} expanded={expanded} toggle={toggle} title="Needs attention" cards={g.needsAttention} now={list?.now} onOpen={open} />
      <Section shared={shared} viewer={list.viewer?.id} expanded={expanded} toggle={toggle} title="Closed without your answer" cards={g.closedWithoutYourAnswer} now={list?.now} onOpen={open} />
      <Section shared={shared} viewer={list.viewer?.id} expanded={expanded} toggle={toggle} title="Set aside" cards={g.setAside} now={list?.now} onOpen={open} />
      <Section shared={shared} viewer={list.viewer?.id} expanded={expanded} toggle={toggle} title="Decided for you" cards={g.decidedForYou} now={list?.now} onOpen={open} />
      {legacy.length > 0 && (
        <section aria-label="Legacy comments"><h2>Legacy &quot;DECISION NEEDED:&quot; comments, read-only ({legacy.length})</h2>
          <ul>{legacy.map((l) => <li key={`${l.node_id}-${l.at}`}>{plainText(l.node_id)} by {plainText(l.author)}: {plainText(l.text)} ({plainText(l.reply_hint)})</li>)}</ul></section>)}
      <button type="button" data-section="History" aria-expanded={history} onClick={() => setHistory(!history)}>History ({g.history.length})</button>
      {history && <ul aria-label="History">{g.history.map((c) => <Row shared={shared} viewer={list.viewer?.id} key={c.id} c={c} now={list?.now} onOpen={open} />)}</ul>}
      {settings}
    </div>
  );
}
