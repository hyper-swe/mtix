/**
 * Why Send is unavailable, as visible text (ADR-008 sections 2.2, 7, 9.4); null when it may go.
 * Implements MTIX-219.20 (B3).
 */
import { plainText } from "./format";
import type { DecisionAnswer, DecisionCard } from "./types";

// Only an entry in answers carries a status. The effective summary omits it.
export function answerStatusLabel(card: DecisionCard, answer: DecisionAnswer | undefined): string {
  if (!answer) return "";
  const status: string | undefined = answer.status;
  if (status !== undefined && status !== "") return typeof status === "string" ? plainText(status) : "";
  if (card.flags?.includes("unsupported_events") || answer.id === card.effective_answer?.id) return "";
  return "Kept, did not decide";
}

// Only the recorded form identifies a choice. A note or recommendation
// cannot stand in for a missing or unfamiliar form.
export function answerLabel(answer: DecisionAnswer, options?: DecisionCard["options"]) {
  if (answer.answer_form === "own") return "Own answer, none of the listed options";
  if (answer.answer_form === "free_text") return "Free text";
  const id = plainText(answer.option);
  if (answer.answer_form !== "option" || !id.trim()) return "Unknown answer form";
  const label = plainText(options?.find(item => item.id === answer.option)?.label);
  return label && label !== id ? label + " (" + id + ")" : id;
}

export function blockedReason(card: DecisionCard, a: { option: string; input: string; note: string; own?: boolean }, opened: ReadonlySet<string>, hasViewer: boolean): string | null {
  if (!hasViewer) {
    const valid = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(card.id);
    return plainText(`You cannot answer here without a session; in a terminal, use mtix decisions answer${valid ? " " + card.id : ""}.`);
  }
  const own = a.own && !a.option && !a.input;
  const opt = own ? undefined : card.options.find((o) => o.id === a.option);
  if (card.options.length > 0 && !opt && !own) return "choose an option first or write your own answer";
  const waiting = card.links.find((l) => l.open_before_answer && !opened.has(l.url));
  if (waiting) return "open the required review page first";
  if (own && !plainText(a.note).trim()) return "write your answer first";
  if (own && plainText(a.note) !== a.note) return "remove control characters from your answer";
  if (opt?.input?.required && a.input.trim() === "") return `enter the required input (${opt.input.type})`;
  if ((opt?.note_required || card.options.length === 0) && a.note.trim() === "") return "a note is required";
  return null;
}
