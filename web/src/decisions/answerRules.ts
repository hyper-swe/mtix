/**
 * Why Send is unavailable, as visible text (ADR-008 sections 2.2, 7, 9.4); null when it may go.
 * Implements MTIX-219.20 (B3).
 */
import { plainText } from "./format";
import type { DecisionCard } from "./types";

export function blockedReason(card: DecisionCard, a: { option: string; input: string; note: string }, opened: ReadonlySet<string>, hasViewer: boolean): string | null {
  if (!hasViewer) {
    const valid = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(card.id);
    return plainText(`You cannot answer here without a session; in a terminal, use mtix decisions answer${valid ? " " + card.id : ""}.`);
  }
  const opt = card.options.find((o) => o.id === a.option);
  if (card.options.length > 0 && !opt) return "choose an option first";
  const waiting = card.links.find((l) => l.open_before_answer && !opened.has(l.url));
  if (waiting) return "open the required review page first";
  if (opt?.input?.required && a.input.trim() === "") return `enter the required input (${opt.input.type})`;
  if ((opt?.note_required || card.options.length === 0) && a.note.trim() === "") return "a note is required";
  return null;
}
