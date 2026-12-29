/**
 * Sorting and sectioning of cards for the list view (ADR-008 sections 2.1, 2.3,
 * 14.1). Implements MTIX-219.20 (B3).
 */
import type { DecisionCard } from "./types";
import { overdueBy } from "./format";

export interface Sections {
  open: DecisionCard[];
  closedWithoutYourAnswer: DecisionCard[];
  needsAttention: DecisionCard[];
  setAside: DecisionCard[];
  decidedForYou: DecisionCard[];
  history: DecisionCard[];
}

const has = (c: DecisionCard, flag: string): boolean => c.view_flags?.includes(flag) ?? false;

/** Sort key: CONFLICTED first, then overdue, then oldest (section 2.1). */
export function sortCards(cards: DecisionCard[], now: string | undefined): DecisionCard[] {
  const rank = (c: DecisionCard): number => (c.state === "conflicted" ? 0 : overdueBy(c.deadline, now) ? 1 : 2);
  return [...cards].sort((a, b) =>
    rank(a) - rank(b) || (a.raised_at ?? "").localeCompare(b.raised_at ?? "") || a.id.localeCompare(b.id));
}

function isAgentDecided(c: DecisionCard): boolean {
  const kind = c.effective_answer?.decider.kind;
  return kind === "agent" && (c.state === "answered" || c.state === "applied");
}

function isLive(c: DecisionCard): boolean {
  if (c.state === "open" || c.state === "conflicted") return true;
  return c.state === "answered" && c.requires_outcome !== false;
}

/**
 * Split cards into the view's sections. Precedence: set aside, closed without
 * your answer, needs attention, decided for you, then open or history.
 * DESIGN-ASSUMPTION: "Decided for you" means answered or applied by an agent decider.
 */
export function groupCards(cards: DecisionCard[], now: string | undefined): Sections {
  const s: Sections = { open: [], closedWithoutYourAnswer: [], needsAttention: [], setAside: [], decidedForYou: [], history: [] };
  for (const c of cards) {
    if (has(c, "set_aside")) s.setAside.push(c);
    else if (has(c, "closed_without_your_answer")) s.closedWithoutYourAnswer.push(c);
    else if (has(c, "needs_attention")) s.needsAttention.push(c);
    else if (isAgentDecided(c)) s.decidedForYou.push(c);
    else if (isLive(c)) s.open.push(c);
    else s.history.push(c);
  }
  s.open = sortCards(s.open, now);
  s.history = [...s.history].sort((a, b) => (b.raised_at ?? "").localeCompare(a.raised_at ?? ""));
  return s;
}

/** Open decisions still waiting for this viewer, not every live outcome. */
export function waitingForViewer(c: DecisionCard, viewer?: string): boolean {
  return Boolean(viewer && (c.state === "open" || c.state === "conflicted") && !has(c, "set_aside")
    && (c.to === viewer || c.answerers.includes(viewer))
    && !c.answers.some(a => a.decider.id === viewer && a.status !== "refused" && !c.refused_answers.includes(a.id)));
}

export function needsYourAnswer(cards: DecisionCard[], viewer: string | undefined): number {
  return cards.filter(c => waitingForViewer(c, viewer)).length;
}

/** Upper-case state word; every state is a word, never colour alone (section 7). */
export function stateWord(c: DecisionCard): string {
  if (c.state === "answered" && c.requires_outcome !== false) return "ANSWERED, awaiting outcome";
  return c.state.toUpperCase();
}

/** Preserve section membership as well as position, but use fresh data. */
export function pinnedSections(previous: Sections, cards: DecisionCard[]): Sections {
  const latest = new Map(cards.map(card => [card.id, card]));
  const pinned = { ...previous };
  for (const key of Object.keys(previous) as (keyof Sections)[]) {
    pinned[key] = previous[key].flatMap(card => latest.get(card.id) ?? []);
  }
  return pinned;
}
