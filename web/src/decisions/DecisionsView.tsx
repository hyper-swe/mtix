/**
 * The Decisions list (ADR-008 sections 2.1, 2.3, 7): a ul of articles sorted
 * conflicted, overdue, oldest; sections for closed without your answer, needs
 * attention, set aside, decided for you, legacy comments and history. The list
 * never reorders under focus: new cards wait behind a "N new, show" button.
 * Implements MTIX-219.20 (B3).
 */
import { type KeyboardEvent, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import { DecisionApiError, type DecisionsClient } from "./api";
import { BoardHistory, type HistoryPlace } from "./BoardHistory";
import { rememberGuestCard, visitDecision, visitHistory } from "./address";
import { useDecisionBadge } from "./useDecisionNavigation";
import { useDecisionFocus } from "./useDecisionFocus";
import { CardDetail } from "./CardDetail";
import { overdueBy, plainText } from "./format";
import { DecisionNotices, DecisionStatus } from "./DecisionStatus";
import { NodeID } from "../components/NodeID";
import { DecisionTime } from "./DecisionTime";
import { pageBindings, type ViewWindow } from "./pageBinding";
import { groupCards, needsYourAnswer, pinnedSections, type Sections, waitingForViewer } from "./grouping";
import type { DecisionCard, DecisionList } from "./types";
import { useDecisions, type Transport } from "./useDecisions";

export interface DecisionsViewProps {
  client: DecisionsClient;
  filterTo?: string;
  filterKeyPrefix?: string;
  mode?: "list" | "card";
  decisionId?: string;
  /** Only the app owns the address. Null denotes the board list. */
  addressId?: string | null;
  historyPage?: boolean;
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
  return (
    <li>
      <article className="cursor-pointer flex flex-wrap items-center gap-3 px-4 py-2.5 border-b border-[var(--color-border)] bg-[var(--color-surface)] hover:bg-[var(--color-hover)] focus-within:bg-[var(--color-accent-muted)]" data-decision-id={c.id} aria-describedby={description} aria-labelledby={heading} tabIndex={-1} data-testid={`card-${twin ? c.id : c.short_id}`}
        onClick={e => {
          if (!e.defaultPrevented && e.button === 0 && !(e.target as Element).closest("button, a")) onOpen(c.id);
        }}
        onKeyDown={(e) => { if (e.key === "Enter" && e.target === e.currentTarget &&
          !e.nativeEvent.isComposing && !e.altKey && !e.ctrlKey && !e.metaKey && !e.shiftKey) onOpen(c.id); }}>
        <div className="min-w-0 flex-auto basis-80 space-y-1 text-xs text-[var(--color-text-secondary)]">
        <h3 className="text-sm font-medium text-[var(--color-text-primary)]" id={heading}>{plainText(c.question) || "(no question)"}</h3>
        <p><DecisionStatus card={c} /> · {c.raised_at ? <DecisionTime value={c.raised_at} now={now} /> : "Age unknown"} · {" "}
          {c.deadline ? <>Due <DecisionTime value={c.deadline} now={now} label={`Deadline ${c.deadline}`} /></> : "No deadline"}
          {late && <strong> OVERDUE by {late}</strong>}</p>
        {waitingForViewer(c, viewer) && <p>Waiting for your answer</p>}
        {viewer && <DecisionNotices card={c} />}
        <p id={description}>Asked by {plainText(c.asker.id)} ({plainText(c.asker.kind)}, declared)
          {c.node_id && <> · <NodeID id={plainText(c.node_id)} className="font-mono text-xs" /></>} · {c.options.length} {c.options.length === 1 ? "option" : "options"}
          {c.view_flags?.includes("needs_attention") && " · Needs attention"}</p>
        <p>{c.recommend ? `Recommended: ${plainText(rec?.label ?? c.recommend.option)}` : "No recommendation"}</p>
        </div>
        <button className="max-w-full" type="button" aria-describedby={heading} onClick={() => onOpen(c.id)}>Open {plainText(c.short_id)}{twin && ` (${plainText(c.id)})`}</button>
      </article>
    </li>
  );
}

function Section({ shared, viewer, title, cards, now, onOpen, expanded, toggle }: {
  shared: ReadonlySet<string>; viewer?: string; expanded: Set<string>; toggle: (title: string) => void; title: string; cards: DecisionCard[]; now?: string; onOpen: (id: string) => void }) {
  const shown = expanded.has(title);
  const attention = cards.filter(c => c.view_flags?.includes("needs_attention")).length;
  if (cards.length === 0) return null;
  return (
    <section className="p-4 border-b border-[var(--color-border)] space-y-2" aria-label={title}>
      <h2 className="font-semibold">{title} ({cards.length})</h2>
      {title === "Set aside" && <p>Set aside locally. A new event brings the decision back without changing your answer.</p>}
      {title === "Needs attention" && <p>Acknowledging a notice clears it locally. A new cause brings it back.</p>}
      {title === "Closed without your answer" && <p>These decisions closed after the local baseline. Older closures appear in History.</p>}
      {title !== "Needs attention" && attention > 0 && <p>Also needs attention: {attention}</p>}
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
  const unresolved = p.addressId && error instanceof DecisionApiError &&
    (error.status === 409 || /AMBIGUOUS/.test(error.code)
      ? "More than one decision matches. " + plainText(error.message) + " " + plainText(error.fix)
      : error.status === 404 || error.status === 400 ? "Decision not on this board." : "");
  if (!card) return <>
    {back && <button type="button" onClick={back}>Back to list</button>}
    <p role={error ? "alert" : "status"}>{unresolved || (error ? plainText(error.message) : "Loading decision")}</p>
  </>;
  const refresh = (at: number) => { if (queue.owns(epoch)) queue.written(at); };
  return <>
    {error && <p role="alert">Stale decision: {plainText(error.message)}</p>}
    <CardDetail linkable={p.addressId !== undefined} key={card.id} card={{ ...card, now: list.now ?? card.now }} client={p.client}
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
  const state = useDecisions({ client, params, suspended: p.historyPage, activityWindow: p.activityWindow, host: p.host, transport: p.transport, initial: p.mode === "card" ? p.decisionId : undefined,
    prefix: p.filterKeyPrefix, pollInterval: p.pollInterval, wsFactory: p.wsFactory, wsUrl: p.wsUrl });
  const list = state.list;
  useDecisionBadge(p.historyPage && p.host ? pageBindings.get(p.host)?.count : undefined);
  useLayoutEffect(() => {
    if (p.historyPage || p.addressId === undefined) return;
    if (p.addressId !== state.selected) state.queue.select(p.addressId);
    else if (state.card && state.card.id !== p.addressId) visitDecision(state.card.id, true);
  }, [p.historyPage, p.addressId, state.queue, state.selected, state.card]);
  useEffect(() => {
    if (p.host && !p.historyPage) pageBindings.get(p.host)?.count(list ? needsYourAnswer(list.items, list.viewer?.id) : 0);
  }, [p.host, list, p.historyPage]);
  useEffect(() => {
    if (p.addressId === undefined || !p.host || !pageBindings.has(p.host)) return;
    const guestCard = !p.historyPage && !list?.viewer && state.card?.id === p.addressId;
    rememberGuestCard(guestCard ? state.card?.id : undefined);
  }, [p.addressId, p.historyPage, p.host, list, state.card]);
  // Only opaque entry IDs travel with browser history. Discard all
  // restored content on a viewer or client change.
  const session = client.sessionId?.();
  const cache = useMemo(() => ({ client, session, epoch: state.epoch, places: new Map<string, HistoryPlace>() }),
    [client, session, state.epoch]);
  const [enabled, setEnabled] = useState(true);
  const returning = useRef(false);
  useLayoutEffect(() => {
    if (p.historyPage) {
      returning.current = true;
      return;
    }
    if (!returning.current || !p.host || !list || p.addressId !== state.selected) return;
    const target = p.addressId ? "article h2[tabindex]" : 'button[data-section="History"]';
    const control = p.host.querySelector<HTMLElement>(target);
    if (!control && !state.error) return;
    returning.current = false;
    if (document.activeElement === document.body) control?.focus();
  }, [p.historyPage, p.host, p.addressId, state.selected, state.error, state.card, list]);
  if (p.historyPage) return <BoardHistory shortcuts={enabled} key={cache.epoch} client={cache.client} places={cache.places} />;
  return <>
    {list ? <Viewer enabled={enabled} setEnabled={setEnabled}
      fromHistory={p.addressId !== undefined && cache.places.has(window.history.state?.fromDecisionHistory)} key={state.epoch} {...p} {...state} list={list} /> :
      <p className="flex h-32 items-center justify-center" role={state.error ? "alert" : "status"}>
        {state.error ? plainText(state.error.message) : state.paused ? "Refresh to load decisions." : p.mode === "card" ? "Loading decision" : "Loading decisions"}
      </p>}
    {(list || state.error || state.paused) && <p className="px-4 pb-4">{state.paused && <span role="status">Updates paused. </span>}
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
  return <p className="px-4 py-2 text-xs text-[var(--color-text-secondary)]">last synced <DecisionTime value={synced} now={Number.isFinite(date.getTime()) ? date.toISOString() : undefined} /></p>;
}

function Viewer(p: Loaded & { enabled: boolean; setEnabled: (value: boolean) => void; fromHistory: boolean }) {
  const { list, error, queue, selected } = p;
  const [focusedOrder, setFocusedOrder] = useState<Sections | null>(null);
  const { root, track, enter, back } = useDecisionFocus(selected);
  const [expanded, setExpanded] = useState(new Set<string>());
  const toggle = (title: string) => setExpanded(previous => {
    const next = new Set(previous);
    if (!next.delete(title)) next.add(title);
    return next;
  });
  const { enabled, setEnabled } = p;
  const [help, setHelp] = useState(false);
  const [hiddenLegacy, setHiddenLegacy] = useState(new Set<string>());
  const [history, setHistory] = useState(false);
  const toggleHistory = () => p.addressId === undefined ? setHistory(value => !value) : visitHistory();
  const cards = useMemo(() => (list?.items ?? []).filter((c) => !p.filterKeyPrefix || (c.key ?? "").startsWith(p.filterKeyPrefix)), [list, p.filterKeyPrefix]);
  const { shownCards, fresh, reveal } = useFrozenOrder(cards, list !== null, `${p.filterTo ?? ""}|${p.filterKeyPrefix ?? ""}`);
  const announced = useRef(new Set<string>());
  const [live, setLive] = useState("");
  useEffect(() => {
    const newly = cards.filter((c) => c.state === "conflicted" && !announced.current.has(c.id));
    newly.forEach((c) => announced.current.add(c.id));
    if (newly.length > 0) setLive(`${newly.length} conflicted decision${newly.length > 1 ? "s" : ""}: ${newly.map((c) => c.short_id).join(", ")}`);
  }, [cards]);

  const open = (id: string) => { enter(id); setFocusedOrder(null); if (p.addressId !== undefined) visitDecision(id); queue.select(id); p.onOpen?.(id); };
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
    else if (!selected && event.key === "h") toggleHistory();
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
  const settings = <section className="flex flex-wrap items-center gap-3 p-4 text-xs text-[var(--color-text-secondary)]" aria-label="Settings">
    <label className="flex items-center gap-2 min-h-6"><input type="checkbox" checked={enabled} onChange={e => setEnabled(e.target.checked)} /> Keyboard shortcuts</label>
    <button type="button" aria-expanded={help} onClick={() => setHelp(value => !value)}>Keyboard help</button>
    {help && <section aria-label="Keyboard help">
      In the list, use j and k to move, Enter to open, and h to toggle history.
      On a card, use a to focus the answer, 1–9 to choose, and Ctrl+Enter to review before sending.
      Press ? to toggle help. Single keys do not apply while typing.
    </section>}
  </section>;
  if (selected) {

    return <div ref={root} tabIndex={-1} onKeyDown={keys}>
      <Detail {...p} backToList={() => {
        if (p.fromHistory) { window.history.back(); return; }
        back();
        if (p.addressId !== undefined) visitDecision(null);
        queue.select(null);
      }} />
      <LastSync list={list} viewVisible={p.viewVisible} sampledAt={p.sampledAt} />
      {settings}
    </div>;
  }
  const g = focusedOrder ? pinnedSections(focusedOrder, shownCards) : groupCards(shownCards, list.now);
  const shared = sharedLabels(shownCards);
  const historyCount = cards.filter(c => c.state !== "open" && c.state !== "conflicted" &&
    (c.state !== "answered" || c.requires_outcome === false)).length;
  const legacy = (p.filterKeyPrefix ? [] : list.legacy ?? []).map(entry => ({
    entry, id: JSON.stringify([list.viewer?.id, entry.event_id ?? entry]),
  })).filter(({ id }) => !hiddenLegacy.has(id));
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
      <header className="flex flex-wrap items-center gap-3 px-4 py-2.5 border-b border-[var(--color-border)]">
        <h1 className="text-sm font-semibold" tabIndex={-1}>Decisions Board</h1>
        {p.addressId !== undefined && <button type="button" data-section="History" onClick={toggleHistory}>History ({historyCount})</button>}
      </header>
      {error && <p role="alert">Could not refresh: {plainText(error.message)}</p>}
      <LastSync list={list} viewVisible={p.viewVisible} sampledAt={p.sampledAt} />
      <div className="px-4 text-sm bg-[var(--color-accent-muted)] [&_p]:py-2" role="status" aria-live="polite" data-testid="live-region">
        {live && <p>{live}</p>}
        {fresh.length > 0 && <p>{fresh.length} new {fresh.length === 1 ? "decision" : "decisions"}</p>}
      </div>
      {fresh.length > 0 && <button data-reveal="" type="button" onClick={() => { setFocusedOrder(null); reveal(); }}>{fresh.length} new, show</button>}

      {list && g.open.length === 0 && <p className="flex h-48 items-center justify-center text-[var(--color-text-secondary)]">No open decisions.</p>}
      <ul aria-label="Open decisions">{g.open.map((c) => <Row shared={shared} viewer={list.viewer?.id} key={c.id} c={c} now={list?.now} onOpen={open} />)}</ul>
      <Section shared={shared} viewer={list.viewer?.id} expanded={expanded} toggle={toggle} title="Needs attention" cards={g.needsAttention} now={list?.now} onOpen={open} />
      <Section shared={shared} viewer={list.viewer?.id} expanded={expanded} toggle={toggle} title="Closed without your answer" cards={g.closedWithoutYourAnswer} now={list?.now} onOpen={open} />
      <Section shared={shared} viewer={list.viewer?.id} expanded={expanded} toggle={toggle} title="Set aside" cards={g.setAside} now={list?.now} onOpen={open} />
      <Section shared={shared} viewer={list.viewer?.id} expanded={expanded} toggle={toggle} title="Decided for you" cards={g.decidedForYou} now={list?.now} onOpen={open} />
      {legacy.length > 0 && (
        <section className="p-4 space-y-2 [&_li]:py-2" aria-label="Legacy comments"><h2>Legacy &quot;DECISION NEEDED:&quot; comments, read-only ({legacy.length})</h2>
          <ul>{legacy.map(({ entry: l, id }) => <li key={id}>
            <p>{plainText(l.node_id)} by {plainText(l.author)}{l.to && <> to {plainText(l.to)}</>}</p>
            <p className="mtix-d-quoted">{plainText(l.text)}</p>
            <code>{plainText(l.reply_hint)}</code>
            <button type="button" onClick={() => setHiddenLegacy(old => new Set(old).add(id))}>Hide in this view</button>
          </li>)}</ul></section>)}
      {p.addressId === undefined && <button className="mx-4 mt-3" type="button" data-section="History" aria-expanded={history} onClick={toggleHistory}>History ({g.history.length})</button>}
      {history && <ul aria-label="History">{g.history.map((c) => <Row shared={shared} viewer={list.viewer?.id} key={c.id} c={c} now={list?.now} onOpen={open} />)}</ul>}
      {settings}
    </div>
  );
}
