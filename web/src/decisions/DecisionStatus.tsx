import { StatusPill } from "../components/StatusBadge";
import { stateWord } from "./grouping";
import type { DecisionCard } from "./types";

export function DecisionStatus({ card }: { card: DecisionCard }) {
  const status = card.state === "conflicted" ? "blocked" : card.state === "answered" ? "in_progress"
    : card.state === "applied" ? "done" : card.state === "open" ? "open" : "cancelled";
  return <StatusPill status={status} label={stateWord(card)} />;
}

// Viewer flags describe the card as a whole, never an individual answer.
export function DecisionNotices({ card }: { card: DecisionCard }) {
  return <>
    {card.view_flags?.includes("answered_as_you_elsewhere") && <p>answered under your id; local origin not confirmed</p>}
    {card.view_flags?.includes("answer_after_withdraw") && <p>your answer arrived after the withdraw</p>}
  </>;
}
